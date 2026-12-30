package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"debug/macho"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const updateDelay = 6 * time.Hour
const maxUpdate = 256 << 20

var updateBusy = errors.New("Установка занята. Завершите задачи и закройте другие экземпляры Studio")

func atomicWrite(p string, b []byte, mode os.FileMode) error {
	f, e := os.CreateTemp(filepath.Dir(p), ".studio-write-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(mode); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), p)
}
func readUpdateFile(p string, limit int64) ([]byte, error) {
	st, e := os.Lstat(p)
	if e != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, errors.New("Не найден файл обновления или неверный размер")
	}
	f, e := os.Open(p)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	now, e := f.Stat()
	if e != nil || !os.SameFile(st, now) {
		return nil, refused
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) != st.Size() {
		return nil, refused
	}
	return b, e
}
func backupLocation(root string) string {
	return filepath.Join(filepath.Dir(root), ".previous-"+bundleName())
}
func bundleName() string {
	if runtime.GOOS == "darwin" {
		return "Local AI Studio.app"
	}
	return "LocalAIStudio"
}
func executableNames() (string, string, string) {
	if runtime.GOOS == "darwin" {
		return "Contents/MacOS/LocalAIStudio", "Contents/Resources/localai-backend", "Contents/Resources"
	}
	return "LocalAIStudio.exe", "Resources/localai-backend.exe", "Resources"
}
func realInstallation() (string, error) {
	exe, e := os.Executable()
	if e != nil {
		return "", e
	}
	_, back, _ := executableNames()
	root := exe
	for range strings.Split(back, "/") {
		root = filepath.Dir(root)
	}
	canonical, e := filepath.EvalSymlinks(root)
	if e != nil || canonical != root || filepath.Base(root) != bundleName() || filepath.Join(root, back) != exe {
		return "", errors.New("Требуется стандартная папка Local AI Studio с правами записи")
	}
	return root, nil
}
func validBundle(root, version string) error {
	gui, back, res := executableNames()
	v, e := readUpdateFile(filepath.Join(root, res, "studio-version.txt"), 64)
	if e != nil || strings.TrimSpace(string(v)) != version {
		return errors.New("Версия клиента не совпадает с манифестом")
	}
	for _, p := range []string{gui, back} {
		path := filepath.Join(root, p)
		if runtime.GOOS == "darwin" {
			f, e := macho.Open(path)
			if e != nil {
				return e
			}
			f.Close()
			if f.Cpu != macho.CpuArm64 || f.Type != macho.TypeExec {
				return errors.New("Требуется Mach-O arm64")
			}
		} else {
			f, e := pe.Open(path)
			if e != nil {
				return e
			}
			f.Close()
			if f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || f.Characteristics&pe.IMAGE_FILE_DLL != 0 {
				return errors.New("Требуется Windows x64")
			}
		}
	}
	if runtime.GOOS == "darwin" {
		b, e := exec.Command("/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", filepath.Join(root, "Contents/Info.plist")).Output()
		if e != nil || strings.TrimSpace(string(b)) != version {
			return errors.New("Неверная версия Info.plist")
		}
		if exec.Command("/usr/bin/codesign", "--verify", "--strict", "--deep", root).Run() != nil {
			return errors.New("Проверка codesign не пройдена")
		}
	}
	return nil
}
func bundleDigest(root string) (string, error) {
	h := sha256.New()
	count := 0
	var total int64
	e := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		count++
		info, e := d.Info()
		if e != nil || !info.Mode().IsRegular() || count > 256 {
			return refused
		}
		total += info.Size()
		if total > 512<<20 {
			return refused
		}
		rel, e := filepath.Rel(root, p)
		if e != nil {
			return e
		}
		fmt.Fprintf(h, "%q %d %d\n", rel, info.Size(), info.Mode().Perm())
		f, e := os.Open(p)
		if e != nil {
			return e
		}
		defer f.Close()
		n, e := io.CopyN(h, f, info.Size())
		if e != nil || n != info.Size() {
			return refused
		}
		return nil
	})
	if e != nil || count == 0 {
		return "", refused
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
func verifyPackage(mBytes, sig, raw []byte, pub ed25519.PublicKey, version, platform string) error {
	m, e := verifySignedManifest(mBytes, sig, pub)
	if e != nil {
		return e
	}
	if m.Version != version || compareSemver(version, AppVersion) <= 0 || platform != runtime.GOOS+"-"+runtime.GOARCH {
		return errors.New("Неверная версия или платформа")
	}
	a, ok := m.Assets[platform]
	name := "LocalAIStudio-" + platform + ".zip"
	if !ok || a.Name != name || a.URL != "https://github.com/"+PinnedRepoOwner+"/"+PinnedRepoName+"/releases/download/v"+version+"/"+name || int64(len(raw)) != a.Size || a.Size <= 0 || a.Size > maxUpdate || fmt.Sprintf("%x", sha256.Sum256(raw)) != a.SHA256 {
		return errors.New("Пакет не соответствует подписанному релизу")
	}
	zr, e := zip.NewReader(bytes.NewReader(raw), a.Size)
	if e != nil {
		return e
	}
	gui, back, res := executableNames()
	expected := map[string]bool{gui: true, back: true}
	for _, f := range []string{"worker.py", "voice.py", "runtime.py", "studio-version.txt", "THIRD_PARTY_NOTICES.md"} {
		expected[res+"/"+f] = true
	}
	if runtime.GOOS == "darwin" {
		for _, p := range []string{"Contents/Info.plist", "Contents/_CodeSignature/CodeResources", "Contents/Resources/WindowAX"} {
			expected[p] = true
		}
	}
	extraSeen := map[string]bool{}
	for _, f := range zr.File {
		p, ok := strings.CutPrefix(f.Name, bundleName()+"/")
		if runtime.GOOS == "darwin" && ok && (p == "Contents/Resources/LocalAIStudio.icns" || p == "Contents/Resources/MetalFXUpscale") && f.Mode().IsRegular() {
			if extraSeen[p] {
				return errors.New("Повтор файла в ZIP")
			}
			extraSeen[p] = true
			continue
		}
		if !ok || !expected[p] || !f.Mode().IsRegular() {
			return errors.New("Неожиданный файл в ZIP")
		}
		delete(expected, p)
	}
	if len(expected) != 0 {
		return errors.New("Неполный комплект обновления")
	}
	return nil
}

type updatePlan struct {
	ID, Version, Platform, CurrentHash string
	Owner, Backend                     int
	Restart, Rollback                  bool
	Manifest, Signature                []byte
}
type installReceipt struct {
	Current, Previous, PreviousHash, Location, Message string
}

func (s *Studio) receiptPath() string { return filepath.Join(s.data, "update-receipt.json") }
func (s *Studio) receipt() installReceipt {
	var v installReceipt
	if b, e := readUpdateFile(s.receiptPath(), 65536); e == nil {
		if json.Unmarshal(b, &v) != nil {
			return installReceipt{}
		}
	}
	return v
}
func (s *Studio) writeReceipt(v installReceipt) error {
	b, _ := json.Marshal(v)
	return atomicWrite(s.receiptPath(), b, 0600)
}
func (s *Studio) cachedZip() string  { return filepath.Join(s.data, "studio-update.zip") }
func (s *Studio) ticketPath() string { return filepath.Join(s.data, "update-ticket") }
func (s *Studio) pending() string {
	b, e := readUpdateFile(s.ticketPath(), 128)
	if e != nil {
		return ""
	}
	return string(b)
}
func (s *Studio) storeTicket(id string) error { return atomicWrite(s.ticketPath(), []byte(id), 0600) }
func (s *Studio) requestInstall(restart, rollback bool, want string) error {
	if !s.updater.mu.TryLock() {
		return updateBusy
	}
	defer s.updater.mu.Unlock()
	if s.updater.owner <= 0 || s.pending() != "" {
		return updateBusy
	}
	s.mu.Lock()
	active := len(s.downloads) > 0
	s.mu.Unlock()
	if active {
		return updateBusy
	}
	root, e := realInstallation()
	if e != nil {
		return e
	}
	home, e := os.UserHomeDir()
	if e != nil || s.data != defaultDataDir(home) {
		return errors.New("Обновление доступно в обычном режиме Studio")
	}
	if e = validBundle(root, AppVersion); e != nil {
		return e
	}
	current, e := bundleDigest(root)
	if e != nil {
		return e
	}
	cfg := s.loadUpdaterConfig()
	job := updatePlan{ID: secret(), Owner: s.updater.owner, Backend: os.Getpid(), CurrentHash: current, Restart: restart, Rollback: rollback, Version: want, Platform: runtime.GOOS + "-" + runtime.GOARCH}
	if rollback {
		rec := s.receipt()
		if rec.Current != AppVersion || rec.Location != root || rec.Previous == "" || rec.Previous != want {
			return errors.New("Предыдущая копия отсутствует")
		}
	} else {
		if !cfg.Enabled || cfg.Ready != want || want == "" || cfg.AvailableVersion != want {
			return errors.New("Сначала загрузите проверенную версию")
		}
		job.Manifest = cfg.SignedBytes
		job.Signature = cfg.Signature
		pub, e := s.releasePubKey()
		if e != nil {
			return e
		}
		raw, e := readUpdateFile(s.cachedZip(), maxUpdate)
		if e != nil {
			return e
		}
		if e = verifyPackage(job.Manifest, job.Signature, raw, pub, want, job.Platform); e != nil {
			return e
		}
	}
	if e = s.storeTicket(job.ID); e != nil {
		return e
	}
	if e = spawnUpdater(root, job); e != nil {
		s.storeTicket("")
		return e
	}
	return nil
}

// Only the current backend is copied. The release supplies neither paths nor commands.
func spawnUpdater(root string, job updatePlan) error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	b, e := readUpdateFile(exe, 64<<20)
	if e != nil {
		return e
	}
	dir, e := os.MkdirTemp(filepath.Dir(root), ".las-helper-")
	if e != nil {
		return errors.New("Нет доступа к папке установки. Переместите Studio в доступную для записи папку пользователя")
	}
	path := filepath.Join(dir, filepath.Base(exe))
	if e = atomicWrite(path, b, 0700); e != nil {
		return e
	}
	input, _ := json.Marshal(job)
	c := exec.Command(path, "--studio-update")
	c.Dir = dir
	configureHelper(c)
	c.Stdin = bytes.NewReader(input)
	if e = c.Start(); e != nil {
		return e
	}
	go c.Wait()
	return nil
}
func runHelper() error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	dir := filepath.Dir(exe)
	if !strings.HasPrefix(filepath.Base(dir), ".las-helper-") {
		return refused
	}
	root := filepath.Join(filepath.Dir(dir), bundleName())
	_, backend, _ := executableNames()
	self, e := readUpdateFile(exe, 64<<20)
	if e != nil {
		return e
	}
	original, e := readUpdateFile(filepath.Join(root, backend), 64<<20)
	if e != nil || !bytes.Equal(self, original) {
		return refused
	}
	var job updatePlan
	if json.NewDecoder(io.LimitReader(os.Stdin, 512<<10)).Decode(&job) != nil || job.Owner <= 0 || job.Backend <= 0 || len(job.ID) != 48 {
		return refused
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	s := Studio{data: defaultDataDir(home)}
	pub, e := s.releasePubKey()
	if e != nil {
		return e
	}
	defer cleanupHelper(exe)
	return s.awaitInstall(root, job, pub, 10*time.Minute)
}
func (s *Studio) awaitInstall(root string, j updatePlan, pub ed25519.PublicKey, limit time.Duration) (err error) {
	defer func() {
		if s.pending() == j.ID {
			if err != nil {
				rec := s.receipt()
				rec.Message = "Обновление не применено. " + err.Error()
				s.writeReceipt(rec)
			}
			s.storeTicket("")
		}
	}()
	deadline := time.Now().Add(limit)
	for processAlive(j.Owner) || processAlive(j.Backend) {
		if s.pending() != j.ID {
			return context.Canceled
		}
		if time.Now().After(deadline) {
			return updateBusy
		}
		time.Sleep(250 * time.Millisecond)
	}
	_, release, e := openPartialFile(filepath.Join(s.data, "studio-session.lock"))
	if e != nil {
		return updateBusy
	}
	defer release()
	if s.pending() != j.ID {
		return context.Canceled
	}
	if err = s.performInstall(root, j, pub, AppVersion); err != nil {
		return err
	}
	return nil
}
func (s *Studio) performInstall(root string, j updatePlan, pub ed25519.PublicKey, base string) error {
	if filepath.Base(root) != bundleName() || j.Platform != runtime.GOOS+"-"+runtime.GOARCH {
		return refused
	}
	real, e := filepath.EvalSymlinks(root)
	if e != nil || real != root {
		return refused
	}
	oldHash, e := bundleDigest(root)
	if e != nil || oldHash != j.CurrentHash {
		return errors.New("Установленное приложение изменилось")
	}
	if e = validBundle(root, base); e != nil {
		return e
	}
	backup := backupLocation(root)
	rec := s.receipt()
	candidate := backup
	if j.Rollback {
		if rec.Current != base || rec.Location != root || rec.Previous != j.Version || compareSemver(j.Version, base) >= 0 {
			return refused
		}
		hash, e := bundleDigest(backup)
		if e != nil || hash != rec.PreviousHash {
			return errors.New("Резервная копия изменилась")
		}
	} else {
		cfg := s.loadUpdaterConfig()
		if !cfg.Enabled || cfg.Ready != j.Version {
			return errors.New("Обновление отключено или отменено")
		}
		raw, e := readUpdateFile(s.cachedZip(), maxUpdate)
		if e != nil {
			return e
		}
		if e = verifyPackage(j.Manifest, j.Signature, raw, pub, j.Version, j.Platform); e != nil {
			return e
		}
		stage, e := os.MkdirTemp(filepath.Dir(root), ".las-stage-")
		if e != nil {
			return e
		}
		defer os.Remove(stage)
		if e = extractSafeZipBytes(raw, stage); e != nil {
			return e
		}
		candidate = filepath.Join(stage, bundleName())
	}
	if e = validBundle(candidate, j.Version); e != nil {
		return e
	}
	if s.pending() != j.ID {
		return context.Canceled
	}
	// Preserve an existing verified backup until a successful replacement.
	archived := ""
	if !j.Rollback {
		if _, e = os.Lstat(backup); e == nil {
			h, e := bundleDigest(backup)
			if e != nil || h != rec.PreviousHash || rec.Location != root {
				return errors.New("Путь отката занят другой копией")
			}
			archived = backup + "-" + secret()[:12]
			if e = os.Rename(backup, archived); e != nil {
				return e
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	if e = exchangeBundles(root, candidate); e != nil {
		if archived != "" {
			os.Rename(archived, backup)
		}
		return e
	}
	if !j.Rollback {
		if e = os.Rename(candidate, backup); e != nil {
			if undo := exchangeBundles(root, candidate); undo != nil {
				return errors.Join(e, undo)
			}
			if archived != "" {
				os.Rename(archived, backup)
			}
			return e
		}
	}
	undo := func(reason error) error {
		if e := exchangeBundles(root, backup); e != nil {
			return errors.Join(reason, e)
		}
		if archived != "" {
			if e := os.Rename(backup, candidate); e == nil {
				os.Rename(archived, backup)
			}
		}
		s.writeReceipt(rec)
		return reason
	}
	if e = validBundle(root, j.Version); e != nil {
		return undo(e)
	}
	next := installReceipt{Location: root, Current: j.Version, Previous: base, PreviousHash: oldHash, Message: "Установлена версия " + j.Version}
	if j.Rollback {
		next.Message = "Восстановлена версия " + j.Version
	}
	if e = s.writeReceipt(next); e != nil {
		return undo(e)
	}
	if j.Restart {
		if e = restartClient(root); e != nil {
			return undo(e)
		}
	}
	return nil
}
