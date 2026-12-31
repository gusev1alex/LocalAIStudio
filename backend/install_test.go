package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpdateOptIn(t *testing.T) {
	var hits atomic.Int32
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
		}
	}))
	defer server.Close()
	s := Studio{data: t.TempDir(), updater: updaterState{testAPIBase: server.URL}}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	closeSession := s.startUpdates(ctx, os.Getpid())
	defer closeSession()
	if _, e := s.updateCycle(ctx, false); e == nil {
		t.Fatal("manual request while disabled")
	}
	if e := s.setUpdateMode(true, false); e != nil {
		t.Fatal(e)
	}
	if _, e := s.updateCycle(ctx, true); e == nil {
		t.Fatal("legacy consent enabled auto")
	}
	if hits.Load() != 0 {
		t.Fatal("unexpected network")
	}
	if e := s.setUpdateMode(true, true); e != nil {
		t.Fatal(e)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("missing background request")
	}
	start := time.Now()
	if e := s.setUpdateMode(false, false); e != nil {
		t.Fatal(e)
	}
	if time.Since(start) > 2*time.Second || hits.Load() != 1 || s.loadUpdaterConfig().Enabled {
		t.Fatal("disable failed")
	}
	if _, e := s.updateCycle(ctx, false); e == nil || hits.Load() != 1 {
		t.Fatal("network after disable")
	}
}
func TestUpdateNoConsentOrBusy(t *testing.T) {
	s := Studio{data: t.TempDir(), gate: make(chan struct{}, 1)}
	for _, q := range []string{`{"action":"install","version":"0.5.2"}`, `{"action":"rollback","confirm":true}`} {
		w := httptest.NewRecorder()
		s.handleUpdater(w, httptest.NewRequest("POST", "/", strings.NewReader(q)))
		if w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
	s.gate <- struct{}{}
	w := httptest.NewRecorder()
	s.handleUpdater(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"action":"install","version":"0.5.2","confirm":true}`)))
	if w.Code != 409 {
		t.Fatal(w.Code)
	}
}
func TestIsolatedUpdateHelper(t *testing.T) {
	app := os.Getenv("STUDIO_UPDATE_FIXTURE")
	if app == "" || runtime.GOOS != "darwin" {
		t.Skip("requires explicit disposable macOS fixture")
	}
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	do := func(c *exec.Cmd) {
		t.Helper()
		if b, e := c.CombinedOutput(); e != nil {
			t.Fatal(e, string(b))
		}
	}
	home := filepath.Join(dir, "home")
	s := Studio{data: defaultDataDir(home)}
	check(os.MkdirAll(s.data, 0700))
	sentinel := filepath.Join(s.data, "history-sentinel")
	check(os.WriteFile(sentinel, []byte("untouched"), 0600))
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	check(e)
	// Compile two throwaway fixtures with their own public key. No runtime override exists.
	makeBundle := func(where, version string) string {
		root := filepath.Join(dir, where, bundleName())
		check(os.MkdirAll(filepath.Dir(root), 0700))
		do(exec.Command("ditto", app, root))
		replace := map[string]string{}
		for _, name := range []string{"main.go", "updater.go"} {
			path, e := filepath.Abs(name)
			check(e)
			b, e := os.ReadFile(path)
			check(e)
			data := strings.ReplaceAll(string(b), PinnedReleasePubKeyHex, hex.EncodeToString(pub))
			data = strings.ReplaceAll(data, `const AppVersion = "`+AppVersion+`"`, `const AppVersion = "`+version+`"`)
			dst := filepath.Join(dir, where, name)
			check(os.WriteFile(dst, []byte(data), 0600))
			replace[path] = dst
		}
		overlay := filepath.Join(dir, where, "overlay.json")
		b, _ := json.Marshal(map[string]any{"Replace": replace})
		check(os.WriteFile(overlay, b, 0600))
		_, back, res := executableNames()
		do(exec.Command("go", "build", "-overlay", overlay, "-trimpath", "-o", filepath.Join(root, back), "."))
		check(os.WriteFile(filepath.Join(root, res, "studio-version.txt"), []byte(version), 0600))
		do(exec.Command("/usr/bin/plutil", "-replace", "CFBundleShortVersionString", "-string", version, filepath.Join(root, "Contents/Info.plist")))
		do(exec.Command("codesign", "--force", "--deep", "--sign", "-", root))
		check(validBundle(root, version))
		return root
	}
	current := makeBundle("live", AppVersion)
	next := "0.5.10"
	candidate := makeBundle("new", next)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	check(filepath.Walk(candidate, func(p string, st os.FileInfo, e error) error {
		if e != nil || st.IsDir() {
			return e
		}
		h, e := zip.FileInfoHeader(st)
		if e != nil {
			return e
		}
		h.Name, _ = filepath.Rel(filepath.Dir(candidate), p)
		h.Method = zip.Deflate
		fw, e := zw.CreateHeader(h)
		if e != nil {
			return e
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		_, e = fw.Write(b)
		return e
	}))
	check(zw.Close())
	raw := buf.Bytes()
	plat := "darwin-arm64"
	name := "LocalAIStudio-" + plat + ".zip"
	repo := PinnedRepoOwner + "/" + PinnedRepoName
	m := ReleaseManifest{Repo: repo, Version: next, Assets: map[string]ReleaseAssetPin{plat: {Name: name, Size: int64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), URL: "https://github.com/" + repo + "/releases/download/v" + next + "/" + name}}}
	b, _ := json.Marshal(m)
	sig := []byte(hex.EncodeToString(ed25519.Sign(priv, b)))
	cfg := UpdaterConfig{Enabled: true, Ready: next, AvailableVersion: next, SignedBytes: b, Signature: sig, Manifest: &m}
	check(s.saveUpdaterConfig(cfg))
	check(atomicWrite(s.cachedZip(), raw, 0600))
	hash, e := bundleDigest(current)
	check(e)
	job := updatePlan{ID: secret(), Owner: 99999991, Backend: 99999992, Version: next, CurrentHash: hash, Platform: plat, Manifest: b, Signature: sig}
	check(s.storeTicket(job.ID))
	busy := job
	busy.Owner = os.Getpid()
	if e := s.awaitInstall(current, busy, pub, time.Millisecond); e != updateBusy {
		t.Fatal("accepted busy owner", e)
	}
	check(s.storeTicket(job.ID))
	if e := verifyPackage(b, sig, raw, pub, next, "windows-amd64"); e == nil {
		t.Fatal("platform")
	}
	if e := verifyPackage(b, sig, raw, pub, AppVersion, plat); e == nil {
		t.Fatal("version")
	}
	if e := verifyPackage(b, []byte("00"), raw, pub, next, plat); e == nil {
		t.Fatal("signature")
	}
	raw[10] ^= 1
	check(atomicWrite(s.cachedZip(), raw, 0600))
	if e := s.performInstall(current, job, pub, AppVersion); e == nil {
		t.Fatal("corrupt cached archive")
	}
	raw[10] ^= 1
	check(atomicWrite(s.cachedZip(), raw, 0600))
	if h, _ := bundleDigest(current); h != hash {
		t.Fatal("failed validation touched app")
	}
	t.Log("busy, platform, version, signature and changed archive rejected")
	// A production helper command with a disposable HOME and no graphical launch.
	child := func(j updatePlan) {
		check(s.storeTicket(j.ID))
		_, back, _ := executableNames()
		helperDir, e := os.MkdirTemp(filepath.Dir(current), ".las-helper-")
		check(e)
		path := filepath.Join(helperDir, filepath.Base(back))
		check(copyFixture(filepath.Join(current, back), path))
		input, _ := json.Marshal(j)
		c := exec.Command(path, "--studio-update")
		c.Dir = helperDir
		c.Env = append(os.Environ(), "HOME="+home)
		c.Stdin = bytes.NewReader(input)
		configureHelper(c)
		do(c)
		if s.pending() != "" {
			t.Fatal("uncleared ticket")
		}
	}
	child(job)
	check(validBundle(current, next))
	check(validBundle(backupLocation(current), AppVersion))
	t.Log("separate helper upgraded disposable .app", AppVersion, "to", next)
	h, e := bundleDigest(current)
	check(e)
	revert := updatePlan{ID: secret(), Owner: job.Owner, Backend: job.Backend, CurrentHash: h, Version: AppVersion, Platform: plat, Rollback: true}
	child(revert)
	check(validBundle(current, AppVersion))
	if h, _ := bundleDigest(current); h != hash {
		t.Fatal("original not fully restored")
	}
	if d, _ := os.ReadFile(sentinel); string(d) != "untouched" {
		t.Fatal("data changed")
	}
	t.Log("separate helper restored identical .app, user data sentinel unchanged")
}
func copyFixture(src, dst string) error {
	b, e := os.ReadFile(src)
	if e != nil {
		return e
	}
	return atomicWrite(dst, b, 0700)
}
