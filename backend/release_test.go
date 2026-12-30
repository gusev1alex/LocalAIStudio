package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestReleaseFiles(t *testing.T) {
	base := os.Getenv("STUDIO_TEST_RELEASE")
	if base == "" {
		t.Skip("requires built archives")
	}
	read := func(p string) []byte {
		b, e := os.ReadFile(filepath.Join(base, p))
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	s := Studio{}
	pub, e := s.releasePubKey()
	if e != nil {
		t.Fatal(e)
	}
	m, e := verifySignedManifest(read("release-manifest.json"), read("release-manifest.json.sig"), pub)
	if e != nil || m.Version != AppVersion || len(m.Assets) != 2 {
		t.Fatal("unverified release", e)
	}
	for plat, target := range map[string]string{"darwin-arm64": "Local AI Studio.app/Contents/Resources/localai-backend", "windows-amd64": "LocalAIStudio/Resources/localai-backend.exe"} {
		a := m.Assets[plat]
		if !isAllowedGitHubReleaseURL(a.URL, "") {
			t.Fatal(a.URL)
		}
		raw := read(a.Name)
		if int64(len(raw)) != a.Size || fmt.Sprintf("%x", sha256.Sum256(raw)) != a.SHA256 {
			t.Fatal("checksum", plat)
		}
		d := t.TempDir()
		if e := extractSafeZipBytes(raw, d); e != nil {
			t.Fatal(e)
		}
		backend, e := os.ReadFile(filepath.Join(d, target))
		if e != nil || !bytes.Contains(backend, []byte(PinnedReleasePubKeyHex)) {
			t.Fatal("missing pin", plat)
		}
		if runtime.GOOS == "darwin" && plat == "darwin-arm64" {
			if b, e := exec.Command("codesign", "--verify", "--strict", "--deep", filepath.Join(d, "Local AI Studio.app")).CombinedOutput(); e != nil {
				t.Fatal(string(b), e)
			}
		}
		t.Log(plat, a.SHA256, a.Size)
	}
}
