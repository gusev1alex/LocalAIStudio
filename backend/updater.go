package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	PinnedRepoOwner = "gusev1alex"
	PinnedRepoName  = "LocalAIStudio"
	// Maintainer Ed25519 release-manifest verification key.
	PinnedReleasePubKeyHex = "67b99069b72d23cacacab1dfc79ee5406a6546e92c66c89ca4d68f9627a21ff4"
)

type ReleaseAssetPin struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type ReleaseManifest struct {
	Repo        string                     `json:"repo"`
	Version     string                     `json:"version"`
	PublishedAt string                     `json:"published_at"`
	Notes       string                     `json:"notes,omitempty"`
	Assets      map[string]ReleaseAssetPin `json:"assets"` // key: "darwin-arm64", "windows-amd64"
}

type UpdaterConfig struct {
	Background             bool   `json:"background"`
	Ready                  string `json:"ready,omitempty"`
	SignedBytes, Signature []byte
	Enabled                bool             `json:"enabled"` // DEFAULT FALSE (explicit opt-in required!)
	LastChecked            int64            `json:"last_checked"`
	AvailableVersion       string           `json:"available_version,omitempty"`
	Manifest               *ReleaseManifest `json:"manifest,omitempty"`
	InstalledUpdate        string           `json:"installed_update,omitempty"`
	RollbackPath           string           `json:"rollback_path,omitempty"`
	TargetDir              string           `json:"target_dir,omitempty"`
}

type updaterState struct {
	owner             int
	wake              chan struct{}
	netMu             sync.Mutex
	cancel            context.CancelFunc
	activity, failure string
	mu                sync.Mutex
	// Test-only hooks (never settable via HTTP API or environment variables in production!)
	testAPIBase string
	testPubKey  ed25519.PublicKey
}

func (s *Studio) updaterConfigPath() string { return filepath.Join(s.data, "updater.json") }

func (s *Studio) loadUpdaterConfig() UpdaterConfig {
	var cfg UpdaterConfig
	if b, err := readUpdateFile(s.updaterConfigPath(), 2<<20); err == nil {
		if json.Unmarshal(b, &cfg) != nil {
			return UpdaterConfig{}
		}
	}
	return cfg
}

func (s *Studio) saveUpdaterConfig(cfg UpdaterConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.updaterConfigPath(), b, 0600)
}
func isAllowedGitHubReleaseURL(rawURL, testBase string) bool {
	if testBase != "" && strings.HasPrefix(rawURL, testBase+"/") {
		return true
	}
	const apiPrefix = "https://api.github.com/repos/" + PinnedRepoOwner + "/" + PinnedRepoName + "/releases"
	const dlPrefix = "https://github.com/" + PinnedRepoOwner + "/" + PinnedRepoName + "/releases/download/"
	return rawURL == apiPrefix+"/latest" || (strings.HasPrefix(rawURL, dlPrefix) && regexp.MustCompile("^v[0-9]+[.][0-9]+[.][0-9]+/[a-zA-Z0-9][a-zA-Z0-9._-]+$").MatchString(strings.TrimPrefix(rawURL, dlPrefix)))
}

func (s *Studio) updaterHTTPClient() *http.Client {
	testBase := s.updater.testAPIBase
	return &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 6 {
				return errors.New("Слишком много перенаправлений")
			}
			if testBase != "" && strings.HasPrefix(r.URL.String(), testBase+"/") {
				return nil
			}
			h := r.URL.Hostname()
			if r.URL.Scheme != "https" || r.URL.User != nil || r.URL.Port() != "" || !(isAllowedGitHubReleaseURL(r.URL.String(), "") || h == "release-assets.githubusercontent.com" || h == "objects.githubusercontent.com") {
				return errors.New("Посторонний хост перенаправления заблокирован")
			}
			return nil
		},
	}
}

func compareSemver(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	pb := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	for i := 0; i < 3; i++ {
		va, vb := 0, 0
		if i < len(pa) {
			va, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(pb[i])
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return 0
}

func (s *Studio) releasePubKey() (ed25519.PublicKey, error) {
	if len(s.updater.testPubKey) == ed25519.PublicKeySize {
		return s.updater.testPubKey, nil
	}
	b, err := hex.DecodeString(PinnedReleasePubKeyHex)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("Некорректный встроенный открытый ключ проверки релизов")
	}
	return ed25519.PublicKey(b), nil
}

func verifySignedManifest(manifestBytes, sigHexBytes []byte, pub ed25519.PublicKey) (*ReleaseManifest, error) {
	sigBytes, err := hex.DecodeString(strings.TrimSpace(string(sigHexBytes)))
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, errors.New("Некорректный формат подписи release-manifest.json.sig")
	}
	if !ed25519.Verify(pub, manifestBytes, sigBytes) {
		return nil, errors.New("Подпись Ed25519 манифеста релиза НЕ ПРОШЛА проверку")
	}
	var m ReleaseManifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return nil, errors.New("Некорректный JSON манифеста релиза")
	}
	if m.Repo != PinnedRepoOwner+"/"+PinnedRepoName {
		return nil, fmt.Errorf("Манифест принадлежит постороннему репозиторию %q", m.Repo)
	}
	if !regexp.MustCompile("^(0|[1-9][0-9]{0,7})([.](0|[1-9][0-9]{0,7})){2}$").MatchString(m.Version) || len(m.Assets) == 0 {
		return nil, errors.New("В манифесте отсутствуют версия или список сборок")
	}
	return &m, nil
}

func (s *Studio) checkGitHubRelease(ctx context.Context) (map[string]any, error) {
	s.updater.mu.Lock()
	defer s.updater.mu.Unlock()

	cfg := s.loadUpdaterConfig()
	if !cfg.Enabled {
		return nil, errors.New("Проверка обновлений выключена по умолчанию. Включите переключатель в разделе Устройство → Обновления.")
	}
	pub, err := s.releasePubKey()
	if err != nil {
		return nil, err
	}
	apiURL := "https://api.github.com/repos/" + PinnedRepoOwner + "/" + PinnedRepoName + "/releases/latest"
	if s.updater.testAPIBase != "" {
		apiURL = s.updater.testAPIBase + "/repos/" + PinnedRepoOwner + "/" + PinnedRepoName + "/releases/latest"
	}
	if !isAllowedGitHubReleaseURL(apiURL, s.updater.testAPIBase) {
		return nil, errors.New("URL релиза отклонён политикой закреплённого репозитория")
	}

	client := s.updaterHTTPClient()
	req, _ := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "LocalAIStudio/"+AppVersion)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Не удалось связаться с GitHub Releases: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		cfg.LastChecked = time.Now().Unix()
		cfg.Ready = ""
		cfg.AvailableVersion = ""
		cfg.Manifest = nil
		if e := s.saveUpdaterConfig(cfg); e != nil {
			return nil, e
		}
		return map[string]any{"up_to_date": true, "current_version": AppVersion, "note": "Публичные релизы в gusev1alex/LocalAIStudio пока не опубликованы."}, nil
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub API вернул HTTP %d", resp.StatusCode)
	}
	var release struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Size               int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&release); err != nil {
		return nil, errors.New("Не удалось прочитать ответ GitHub Releases")
	}

	if !regexp.MustCompile("^v[0-9]+[.][0-9]+[.][0-9]+$").MatchString(release.TagName) {
		return nil, errors.New("Некорректный тег")
	}
	var manifestURL, sigURL string
	for _, a := range release.Assets {
		if !isAllowedGitHubReleaseURL(a.BrowserDownloadURL, s.updater.testAPIBase) || (s.updater.testAPIBase == "" && !strings.HasSuffix(a.BrowserDownloadURL, "/"+release.TagName+"/"+a.Name)) {
			return nil, fmt.Errorf("Посторонний URL ассета %s заблокирован", a.Name)
		}
		switch a.Name {
		case "release-manifest.json":
			manifestURL = a.BrowserDownloadURL
		case "release-manifest.json.sig":
			sigURL = a.BrowserDownloadURL
		}
	}
	if manifestURL == "" || sigURL == "" {
		return nil, errors.New("Релиз не содержит подписанного release-manifest.json и release-manifest.json.sig")
	}

	fetchBytes := func(u string, maxBytes int64) ([]byte, error) {
		rq, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
		rq.Header.Set("User-Agent", "LocalAIStudio/"+AppVersion)
		rs, e := client.Do(rq)
		if e != nil {
			return nil, e
		}
		defer rs.Body.Close()
		if rs.StatusCode != 200 {
			return nil, fmt.Errorf("HTTP %d при загрузке %s", rs.StatusCode, filepath.Base(u))
		}
		return io.ReadAll(io.LimitReader(rs.Body, maxBytes))
	}
	mBytes, err := fetchBytes(manifestURL, 256<<10)
	if err != nil {
		return nil, err
	}
	sBytes, err := fetchBytes(sigURL, 4096)
	if err != nil {
		return nil, err
	}
	manifest, err := verifySignedManifest(mBytes, sBytes, pub)
	if err != nil {
		return nil, err
	}

	platKey := runtime.GOOS + "-" + runtime.GOARCH
	asset, hasAsset := manifest.Assets[platKey]
	if hasAsset && !isAllowedGitHubReleaseURL(asset.URL, s.updater.testAPIBase) {
		return nil, errors.New("URL архива обновления не принадлежит закреплённому репозиторию gusev1alex/LocalAIStudio")
	}

	if release.TagName != "v"+manifest.Version {
		return nil, errors.New("Версия не соответствует тегу")
	}
	if !bytes.Equal(cfg.SignedBytes, mBytes) {
		cfg.Ready = ""
	}
	cfg.SignedBytes = mBytes
	cfg.Signature = sBytes
	newer := compareSemver(manifest.Version, AppVersion) > 0
	cfg.LastChecked = time.Now().Unix()
	if newer && hasAsset {
		cfg.AvailableVersion = manifest.Version
		cfg.Manifest = manifest
	} else {
		cfg.AvailableVersion = ""
		cfg.Manifest = nil
		cfg.Ready = ""
	}
	if e := s.saveUpdaterConfig(cfg); e != nil {
		return nil, e
	}

	return map[string]any{
		"current_version":   AppVersion,
		"latest_version":    manifest.Version,
		"update_available":  newer && hasAsset,
		"platform":          platKey,
		"signature_valid":   true,
		"pinned_repository": PinnedRepoOwner + "/" + PinnedRepoName,
		"notes":             manifest.Notes,
	}, nil
}

func (s *Studio) applyVerifiedUpdate(ctx context.Context) (map[string]any, error) {
	s.updater.mu.Lock()
	defer s.updater.mu.Unlock()

	cfg := s.loadUpdaterConfig()
	if !cfg.Enabled {
		return nil, errors.New("Обновления отключены пользователем")
	}
	if cfg.Manifest == nil || cfg.AvailableVersion == "" {
		return nil, errors.New("Нет проверенного доступного обновления; сначала выполните проверку")
	}
	pub, err := s.releasePubKey()
	if err != nil {
		return nil, err
	}
	signed, err := verifySignedManifest(cfg.SignedBytes, cfg.Signature, pub)
	if err != nil || signed.Version != cfg.AvailableVersion || compareSemver(signed.Version, AppVersion) <= 0 {
		return nil, errors.New("Проверка подписи или версии не пройдена")
	}
	cfg.Manifest = signed
	if cfg.Manifest.Repo != PinnedRepoOwner+"/"+PinnedRepoName {
		return nil, errors.New("Недопустимый репозиторий манифеста")
	}
	platKey := runtime.GOOS + "-" + runtime.GOARCH
	asset, ok := cfg.Manifest.Assets[platKey]
	if !ok {
		return nil, fmt.Errorf("В манифесте нет сборки для %s", platKey)
	}
	if len(asset.SHA256) != 64 || asset.Size <= 0 || asset.Size > 256<<20 || (s.updater.testAPIBase == "" && !strings.HasSuffix(asset.URL, "/v"+signed.Version+"/"+asset.Name)) || !isAllowedGitHubReleaseURL(asset.URL, s.updater.testAPIBase) {
		return nil, errors.New("Недопустимые параметры SHA-256 или URL пакета обновления")
	}

	client := s.updaterHTTPClient()
	req, err := http.NewRequestWithContext(ctx, "GET", asset.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "LocalAIStudio/"+AppVersion)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Загрузка пакета завершилась с HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, asset.Size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != asset.Size {
		return nil, errors.New("Размер загруженного архива не совпадает с подписанным манифестом")
	}
	sum := sha256.Sum256(raw)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), asset.SHA256) {
		return nil, errors.New("SHA-256 архива обновления НЕ СОВПАЛ с подписанным манифестом")
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.updater.testAPIBase == "" {
		if e := verifyPackage(cfg.SignedBytes, cfg.Signature, raw, pub, signed.Version, platKey); e != nil {
			return nil, e
		}
	}
	if e := atomicWrite(s.cachedZip(), raw, 0600); e != nil {
		return nil, e
	}
	cfg.Ready = signed.Version
	if e := s.saveUpdaterConfig(cfg); e != nil {
		return nil, e
	}
	return map[string]any{"ready": cfg.Ready}, nil
}
func extractSafeZipBytes(raw []byte, destDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return errors.New("Архив обновления должен быть корректным ZIP-пакетом")
	}
	if err := os.MkdirAll(destDir, 0700); err != nil {
		return err
	}
	if len(zr.File) == 0 || len(zr.File) > 4096 {
		return errors.New("invalid archive count")
	}
	root, err := os.OpenRoot(destDir)
	if err != nil {
		return err
	}
	defer root.Close()
	seen := map[string]bool{}
	var totalOut int64
	for _, f := range zr.File {
		if f.Mode()&os.ModeSymlink != 0 {
			return errors.New("Символьные ссылки в пакете обновления запрещены")
		}
		name := strings.TrimSuffix(f.Name, "/")
		k := strings.ToLower(name)
		if seen[k] || !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") || !filepath.IsLocal(name) || (!f.FileInfo().IsDir() && !f.Mode().IsRegular()) {
			return errors.New("unsafe zip entry")
		}
		for _, part := range strings.Split(name, "/") {
			if strings.TrimRight(part, ". ") != part {
				return errors.New("unsafe zip component")
			}
		}
		seen[k] = true
		target := filepath.FromSlash(name)
		if f.FileInfo().IsDir() {
			if err := root.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		b, rerr := io.ReadAll(io.LimitReader(rc, (256<<20)+1))
		rc.Close()
		if rerr != nil || int64(len(b)) > 256<<20 {
			return errors.New("Превышен допустимый размер файла в обновлении")
		}
		totalOut += int64(len(b))
		if totalOut > 512<<20 {
			return errors.New("Превышен суммарный лимит распаковки обновления")
		}
		perm := os.FileMode(0600)
		if f.Mode()&0111 != 0 || strings.HasSuffix(strings.ToLower(f.Name), ".exe") {
			perm = 0700
		}
		out, err := root.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if err != nil {
			return err
		}
		_, err = out.Write(b)
		cerr := out.Close()
		if err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Studio) updaterStatus() map[string]any {
	cfg := s.loadUpdaterConfig()
	rec := s.receipt()
	s.updater.netMu.Lock()
	defer s.updater.netMu.Unlock()
	prev := ""
	if root, e := realInstallation(); e == nil && rec.Location == root && rec.Current == AppVersion && compareSemver(rec.Previous, AppVersion) < 0 {
		prev = rec.Previous
	}
	return map[string]any{"enabled": cfg.Enabled, "background": cfg.Background, "current_version": AppVersion, "pinned_repository": PinnedRepoOwner + "/" + PinnedRepoName, "last_checked": cfg.LastChecked, "available_version": cfg.AvailableVersion, "ready": cfg.Ready, "previous": prev, "scheduled": s.pending() != "", "result": rec.Message, "activity": s.updater.activity, "failure": s.updater.failure}
}
func (s *Studio) setUpdateMode(enabled, background bool) error {
	s.updater.netMu.Lock()
	if s.updater.cancel != nil {
		s.updater.cancel()
	}
	s.updater.netMu.Unlock()
	s.updater.mu.Lock()
	defer s.updater.mu.Unlock()
	cfg := s.loadUpdaterConfig()
	cfg.Enabled = enabled
	cfg.Background = enabled && background
	if !enabled {
		if e := s.storeTicket(""); e != nil {
			return e
		}
	}
	if e := s.saveUpdaterConfig(cfg); e != nil {
		return e
	}
	select {
	case s.updater.wake <- struct{}{}:
	default:
	}
	return nil
}
func (s *Studio) updateCycle(parent context.Context, background bool) (res map[string]any, err error) {
	u := &s.updater
	u.netMu.Lock()
	if u.cancel != nil {
		u.netMu.Unlock()
		return nil, updateBusy
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	u.cancel = cancel
	u.activity = "Проверка релиза"
	u.failure = ""
	u.netMu.Unlock()
	defer func() {
		cancel()
		u.netMu.Lock()
		defer u.netMu.Unlock()
		u.activity = ""
		u.cancel = nil
		if err != nil && !errors.Is(err, context.Canceled) {
			u.failure = err.Error()
		}
	}()
	cfg := s.loadUpdaterConfig()
	if !cfg.Enabled || background && !cfg.Background || s.pending() != "" {
		return nil, errors.New("Проверка выключена или уже назначена установка")
	}
	res, err = s.checkGitHubRelease(ctx)
	if err != nil {
		return nil, err
	}
	if res["update_available"] != true {
		return res, nil
	}
	u.netMu.Lock()
	u.activity = "Загрузка и проверка пакета"
	u.netMu.Unlock()
	cfg = s.loadUpdaterConfig()
	if background && !cfg.Background {
		return nil, context.Canceled
	}
	if cfg.Ready == cfg.AvailableVersion && cfg.Ready != "" {
		if raw, e := readUpdateFile(s.cachedZip(), maxUpdate); e == nil {
			if pub, e := s.releasePubKey(); e == nil && verifyPackage(cfg.SignedBytes, cfg.Signature, raw, pub, cfg.Ready, runtime.GOOS+"-"+runtime.GOARCH) == nil {
				return res, nil
			}
		}
	}
	_, err = s.applyVerifiedUpdate(ctx)
	return res, err
}
func (s *Studio) startUpdates(ctx context.Context, owner int) func() {
	s.updater.owner = owner
	s.updater.wake = make(chan struct{}, 1)
	lock := filepath.Join(s.data, "studio-session.lock")
	if info, e := os.Lstat(lock); e == nil && !info.Mode().IsRegular() {
		panic("Неверная блокировка Studio")
	}
	f, e := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		panic(e)
	}
	for i := 0; shareSession(f) != nil; i++ {
		if i >= 30 {
			panic("Установка Studio занята")
		}
		time.Sleep(100 * time.Millisecond)
	}
	go func() {
		timer := time.NewTimer(12 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-s.updater.wake:
			}
			cfg := s.loadUpdaterConfig()
			delay := updateDelay
			if cfg.Enabled && cfg.Background && s.pending() == "" {
				due := time.Until(time.Unix(cfg.LastChecked, 0).Add(updateDelay))
				if due > 0 && due <= updateDelay {
					delay = due
				} else if _, e := s.updateCycle(ctx, true); e != nil {
					delay = 30 * time.Minute
				}
			}
			timer.Reset(delay)
		}
	}()
	return func() { f.Close() }
}
func (s *Studio) handleUpdater(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		writeJSON(w, 200, s.updaterStatus())
		return
	}
	if r.Method != "POST" {
		fail(w, 405, "POST only")
		return
	}
	var q struct {
		Action, Version                       string
		Enabled, Background, Confirm, Restart bool
	}
	if decode(r, 4096, &q) != nil {
		fail(w, 400, "Некорректный запрос")
		return
	}
	var err error
	switch q.Action {
	case "toggle":
		err = s.setUpdateMode(q.Enabled, q.Background)
	case "check":
		res, e := s.updateCycle(r.Context(), false)
		if e == nil {
			writeJSON(w, 200, res)
			return
		}
		err = e
	case "install", "rollback":
		if !q.Confirm || q.Version == "" {
			fail(w, 400, "Подтвердите выбранную версию")
			return
		}
		if !s.lock(w) {
			return
		}
		defer s.unlock()
		err = s.requestInstall(q.Restart, q.Action == "rollback", q.Version)
	case "cancel":
		err = s.storeTicket("")
	default:
		fail(w, 400, "Неизвестное действие")
		return
	}
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, s.updaterStatus())
}
