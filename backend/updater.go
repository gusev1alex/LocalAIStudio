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
	mu sync.Mutex
	// Test-only hooks (never settable via HTTP API or environment variables in production!)
	testAPIBase string
	testPubKey  ed25519.PublicKey
	testTarget  string
}

func (s *Studio) updaterConfigPath() string { return filepath.Join(s.data, "updater.json") }

func (s *Studio) loadUpdaterConfig() UpdaterConfig {
	var cfg UpdaterConfig
	if b, err := os.ReadFile(s.updaterConfigPath()); err == nil {
		_ = json.Unmarshal(b, &cfg)
	}
	return cfg
}

func (s *Studio) saveUpdaterConfig(cfg UpdaterConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.updaterConfigPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.updaterConfigPath())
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
		_ = s.saveUpdaterConfig(cfg)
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
	cfg.SignedBytes = mBytes
	cfg.Signature = sBytes
	newer := compareSemver(manifest.Version, AppVersion) > 0 && compareSemver(manifest.Version, cfg.InstalledUpdate) > 0
	cfg.LastChecked = time.Now().Unix()
	if newer && hasAsset {
		cfg.AvailableVersion = manifest.Version
		cfg.Manifest = manifest
	} else {
		cfg.AvailableVersion = ""
		cfg.Manifest = nil
	}
	_ = s.saveUpdaterConfig(cfg)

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
	if err != nil || signed.Version != cfg.AvailableVersion || compareSemver(signed.Version, AppVersion) <= 0 || compareSemver(signed.Version, cfg.InstalledUpdate) <= 0 {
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

	upDir := filepath.Join(s.data, "updater")
	if err := os.MkdirAll(upDir, 0700); err != nil {
		return nil, err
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

	targetDir := s.updater.testTarget
	if targetDir == "" {
		targetDir = filepath.Join(upDir, "installed-app")
	}
	stageDir := filepath.Join(upDir, "stage-"+secret()[:10])
	if err := extractSafeZipBytes(raw, stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return nil, err
	}
	rollbackDir := filepath.Join(upDir, "rollback-"+AppVersion+"-"+strconv.FormatInt(time.Now().Unix(), 10))
	hadExisting := false
	if _, err := os.Lstat(targetDir); err == nil {
		hadExisting = true
		if err := os.Rename(targetDir, rollbackDir); err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, fmt.Errorf("Не удалось подготовить резервную копию для отката: %w", err)
		}
	} else {
		_ = os.MkdirAll(filepath.Dir(targetDir), 0700)
	}
	if err := os.Rename(stageDir, targetDir); err != nil {
		if hadExisting {
			_ = os.Rename(rollbackDir, targetDir)
		}
		_ = os.RemoveAll(stageDir)
		return nil, fmt.Errorf("Атомарная замена не удалась (выполнен откат): %w", err)
	}

	cfg.InstalledUpdate = cfg.AvailableVersion
	cfg.AvailableVersion = ""
	cfg.TargetDir = targetDir
	if hadExisting {
		cfg.RollbackPath = rollbackDir
	}
	_ = s.saveUpdaterConfig(cfg)
	return map[string]any{
		"applied_version": cfg.InstalledUpdate,
		"target_dir":      targetDir,
		"rollback_ready":  hadExisting,
		"sha256_verified": asset.SHA256,
	}, nil
}

func (s *Studio) rollbackUpdate() (map[string]any, error) {
	s.updater.mu.Lock()
	defer s.updater.mu.Unlock()

	cfg := s.loadUpdaterConfig()
	if cfg.RollbackPath == "" || cfg.TargetDir == "" {
		return nil, errors.New("Резервная копия для отката отсутствует")
	}
	dir := filepath.Join(s.data, "updater")
	target := s.updater.testTarget
	if target == "" {
		target = filepath.Join(dir, "installed-app")
	}
	if cfg.TargetDir != target || filepath.Dir(cfg.RollbackPath) != dir || !regexp.MustCompile("^rollback-[0-9.]+-[0-9]+$").MatchString(filepath.Base(cfg.RollbackPath)) {
		return nil, errors.New("Неверный путь отката")
	}
	if st, err := os.Lstat(cfg.RollbackPath); err != nil || !st.IsDir() {
		return nil, errors.New("Каталог резервной копии не найден на диске")
	}
	discard := cfg.TargetDir + ".discard-" + secret()[:8]
	hadCurrent := false
	if _, err := os.Lstat(cfg.TargetDir); err == nil {
		hadCurrent = true
		if err := os.Rename(cfg.TargetDir, discard); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(cfg.RollbackPath, cfg.TargetDir); err != nil {
		if hadCurrent {
			_ = os.Rename(discard, cfg.TargetDir)
		}
		return nil, err
	}
	_ = os.RemoveAll(discard)
	restoredTo := cfg.TargetDir
	cfg.RollbackPath = ""
	cfg.InstalledUpdate = ""
	_ = s.saveUpdaterConfig(cfg)
	return map[string]any{"rolled_back": true, "restored_dir": restoredTo}, nil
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
	return map[string]any{
		"current_version":   AppVersion,
		"pinned_repository": PinnedRepoOwner + "/" + PinnedRepoName,
		"enabled":           cfg.Enabled,
		"last_checked":      cfg.LastChecked,
		"available_version": cfg.AvailableVersion,
		"installed_update":  cfg.InstalledUpdate,
		"can_rollback":      cfg.RollbackPath != "",
	}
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
		Action  string `json:"action"` // toggle, check, apply, rollback
		Enabled bool   `json:"enabled"`
		Confirm bool   `json:"confirm"`
	}
	if decode(r, 4096, &q) != nil {
		fail(w, 400, "Некорректный запрос обновлений")
		return
	}
	switch q.Action {
	case "toggle":
		s.updater.mu.Lock()
		cfg := s.loadUpdaterConfig()
		cfg.Enabled = q.Enabled
		err := s.saveUpdaterConfig(cfg)
		s.updater.mu.Unlock()
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, s.updaterStatus())
	case "check":
		res, err := s.checkGitHubRelease(r.Context())
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		writeJSON(w, 200, res)
	case "apply":
		if !q.Confirm {
			fail(w, 400, "Требуется явное подтверждение установки обновления")
			return
		}
		res, err := s.applyVerifiedUpdate(r.Context())
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		writeJSON(w, 200, res)
	case "rollback":
		res, err := s.rollbackUpdate()
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		writeJSON(w, 200, res)
	default:
		fail(w, 400, "Неизвестное действие обновлений")
	}
}
