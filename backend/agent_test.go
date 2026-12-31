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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentWorkspaceSandboxAndSymlinks(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "appdata")
	ws := filepath.Join(home, "project")
	outside := filepath.Join(home, "outside-secret.txt")
	if err := os.WriteFile(outside, []byte("TOP-SECRET"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateWorkspaceRoot("/", home, data); err == nil {
		t.Fatal("root accepted as workspace")
	}
	if _, err := validateWorkspaceRoot(home, home, data); err == nil {
		t.Fatal("home root accepted as workspace")
	}
	if e := os.MkdirAll(ws, 0700); e != nil {
		t.Fatal(e)
	}
	realWS, err := validateWorkspaceRoot(ws, home, data)
	if err != nil {
		t.Fatal(err)
	}
	// Traversal
	if _, _, err := resolveWorkspacePath(realWS, "../outside-secret.txt", false); err == nil {
		t.Fatal("path traversal allowed")
	}
	// Symlink escape
	linkPath := filepath.Join(realWS, "escape-link.txt")
	if err := os.Symlink(outside, linkPath); err == nil {
		if _, err := toolReadFile(realWS, "escape-link.txt"); err == nil {
			t.Fatal("symlink read escape allowed")
		}
		if _, err := toolWriteFile(realWS, "escape-link.txt", "overwrite"); err == nil {
			t.Fatal("symlink write escape allowed")
		}
	}
	// Sensitive file names blocked even inside workspace
	for _, secretName := range []string{".env", "keys/id_rsa", "launcher_accounts.json", "config/client_secret.json"} {
		if _, err := toolWriteFile(realWS, secretName, "x"); err == nil {
			t.Fatalf("sensitive write allowed: %s", secretName)
		}
	}
	// Arbitrary shell & inline eval blocked
	if _, err := execSafeCommand(context.Background(), realWS, ".", "sh", []string{"-c", "echo pwn"}, 5*time.Second); err == nil {
		t.Fatal("arbitrary shell allowed")
	}
	if _, err := execSafeCommand(context.Background(), realWS, ".", "python3", []string{"-c", "print(1)"}, 5*time.Second); err == nil {
		t.Fatal("python -c allowed")
	}
	if _, err := execSafeCommand(context.Background(), realWS, ".", "git", []string{"push"}, 5*time.Second); err == nil {
		t.Fatal("git push allowed")
	}
}

type mockCompDriver struct {
	acted []GUIAction
}

func (m *mockCompDriver) Permissions() ComputerPermissions {
	return ComputerPermissions{Platform: "test", ScreenRecording: true, Accessibility: true, UIAutomation: true}
}
func (m *mockCompDriver) ListWindows() ([]WindowInfo, error) {
	return []WindowInfo{
		{ID: 42, Owner: "Minecraft", Title: "Minecraft 1.21.4", Bounds: [4]int{100, 100, 800, 600}},
	}, nil
}
func (m *mockCompDriver) CaptureWindow(windowID int) ([]byte, WindowInfo, error) {
	return []byte("\x89PNG\r\n\x1a\nmock"), WindowInfo{ID: windowID, Owner: "Minecraft", Title: "Minecraft 1.21.4", Bounds: [4]int{100, 100, 800, 600}}, nil
}
func (m *mockCompDriver) ActWindow(win WindowInfo, act GUIAction) error {
	m.acted = append(m.acted, act)
	return nil
}

func TestComputerUseOptInAndWindowPinning(t *testing.T) {
	if !isSensitiveWindow("1Password", "Vault") || !isSensitiveWindow("Telegram", "Chat") || isSensitiveWindow("Minecraft", "Minecraft 1.21.4") {
		t.Fatal("sensitive window filter regression")
	}
	drv := &mockCompDriver{}
	s := Studio{gate: make(chan struct{}, 1), computer: computerState{driver: drv}}
	// Must reject before opt-in
	if _, err := s.computerObserveApproved(42); err == nil {
		t.Fatal("observed without opt-in")
	}
	// Pin window 42 via HTTP handler
	w := httptest.NewRecorder()
	s.handleComputerState(w, httptest.NewRequest("POST", "/api/computer/state", strings.NewReader(`{"opt_in":true,"window_id":42}`)))
	if w.Code != 200 {
		t.Fatalf("pin failed: %d %s", w.Code, w.Body.String())
	}
	// Unapproved window 99 must fail
	if _, err := s.computerObserveApproved(99); err == nil {
		t.Fatal("observed unapproved window")
	}
	// Out-of-window click must fail
	if _, err := s.computerActApproved(42, GUIAction{Kind: "click", X: 950, Y: 200}); err == nil {
		t.Fatal("out-of-bounds click allowed")
	}
	// Approved in-window click succeeds
	if _, err := s.computerActApproved(42, GUIAction{Kind: "click", X: 200, Y: 180}); err != nil || len(drv.acted) != 1 {
		t.Fatalf("approved click failed: %v", err)
	}
}

func TestMinecraftScaffoldRealCompileVerifyAndIsolatedInstall(t *testing.T) {
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "ws")
	mcDir := filepath.Join(tmp, "minecraft")
	t.Setenv("LOCALAI_MINECRAFT_DIR", mcDir)

	// Seed existing world & accounts that MUST NOT be touched
	worldFile := filepath.Join(mcDir, "saves", "AlexWorld", "level.dat")
	acctFile := filepath.Join(mcDir, "launcher_accounts.json")
	profFile := filepath.Join(mcDir, "launcher_profiles.json")
	_ = os.MkdirAll(filepath.Dir(worldFile), 0700)
	_ = os.WriteFile(worldFile, []byte("WORLD-DATA-V1"), 0600)
	_ = os.WriteFile(acctFile, []byte(`{"accounts":{"secret":"DO-NOT-TOUCH"}}`), 0600)
	_ = os.WriteFile(profFile, []byte(`{"profiles":{"vanilla":{"name":"Vanilla","lastVersionId":"1.21.4"}},"version":3}`), 0600)

	s := Studio{home: tmp, data: filepath.Join(tmp, "data")}
	env := s.inspectMinecraftEnv()
	if env["java_available"] != true {
		t.Skip("JDK not installed on this runner")
	}

	if e := os.MkdirAll(ws, 0700); e != nil {
		t.Fatal(e)
	}
	realWS, err := validateWorkspaceRoot(ws, tmp, s.data)
	if err != nil {
		t.Fatal(err)
	}
	scaf, err := scaffoldMinecraftMod(realWS, "localai_hello", "Local AI Hello", "1.21.4", "fabric", "localai", "Привет из теста 0.5.0!")
	if err != nil {
		t.Fatal(err)
	}
	if scaf["mod_id"] != "localai_hello" {
		t.Fatalf("unexpected scaffold: %+v", scaf)
	}

	built, code, err := buildMinecraftMod(context.Background(), realWS, "localai_hello", "local_jdk")
	if err != nil || code != 0 {
		t.Fatalf("build failed (code=%d): %v %+v", code, err, built)
	}
	if built["valid"] != true || built["bytecode_java"] != 21 {
		t.Fatalf("unexpected jar verification: %+v", built)
	}
	if logs, _ := built["logs"].(string); !strings.Contains(logs, "SMOKE_OK:") {
		t.Fatalf("JVM smoke runner did not execute compiled mod: %s", logs)
	}

	jarRel := "localai_hello/build/libs/localai_hello-0.1.0.jar"
	// Dry-run install must not create isolated profile dir
	dryRes, err := s.installMinecraftMod(realWS, jarRel, "1.21.4", "fabric", true)
	if err != nil || dryRes["dry_run"] != true {
		t.Fatalf("dry-run failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mcDir, "profiles")); err == nil {
		t.Fatal("dry-run wrote to minecraft directory")
	}

	// Approved install writes ONLY to isolated profile + backs up launcher_profiles.json
	fixtureLoader(t, mcDir, "1.21.4")
	instRes, err := s.installMinecraftMod(realWS, jarRel, "1.21.4", "fabric", false)
	if err != nil || instRes["installed"] != true {
		t.Fatalf("install failed: %v %+v", err, instRes)
	}
	installedJar := filepath.Join(mcDir, "profiles", "localai-1.21.4-fabric", "mods", "localai_hello-0.1.0.jar")
	if st, err := os.Stat(installedJar); err != nil || st.Size() == 0 {
		t.Fatalf("installed jar missing: %v", err)
	}
	// Verify existing world, accounts, and vanilla profile untouched
	if b, _ := os.ReadFile(worldFile); string(b) != "WORLD-DATA-V1" {
		t.Fatal("world modified!")
	}
	if b, _ := os.ReadFile(acctFile); !strings.Contains(string(b), "DO-NOT-TOUCH") {
		t.Fatal("accounts modified!")
	}
	if b, _ := os.ReadFile(profFile); !strings.Contains(string(b), `"vanilla"`) || !strings.Contains(string(b), `"localai-1.21.4-fabric"`) {
		t.Fatalf("profiles corrupted: %s", string(b))
	}
}

func TestAgentOrchestrationApprovalPauseAndResume(t *testing.T) {
	tmp := t.TempDir()
	mcDir := filepath.Join(tmp, "mc")
	t.Setenv("LOCALAI_MINECRAFT_DIR", mcDir)
	s := Studio{
		home:   tmp,
		data:   filepath.Join(tmp, "data"),
		gate:   make(chan struct{}, 1),
		models: []Model{{ID: "qwen2", Name: "Qwen 2B", Kind: "chat"}},
	}
	stepNum := 0
	s.agent.llmHook = func(ctx context.Context, model string, msgs []Message) (string, error) {
		stepNum++
		switch stepNum {
		case 1:
			return `{"thought":"Создаю план","tool":"update_plan","args":{"steps":[{"title":"Создать файл","status":"in_progress"},{"title":"Проверить","status":"pending"}]}}`, nil
		case 2:
			return `{"thought":"Пишу файл в workspace (потребует разрешения workspace_write)","tool":"write_file","args":{"path":"hello.txt","content":"hello agent"}}`, nil
		default:
			return `{"thought":"Готово","tool":"finish_task","args":{"summary":"Файл hello.txt создан после подтверждения."}}`, nil
		}
	}

	// Start WITHOUT workspace_write pre-approved -> must pause at awaiting_approval
	if e := os.MkdirAll(filepath.Join(tmp, "ws"), 0700); e != nil {
		t.Fatal(e)
	}
	// Windows t.TempDir can be returned with an 8.3 alias; the production API
	// correctly requires an explicit canonical path. Resolve the fixture first
	// and JSON-encode the path rather than hand-assembling Windows separators.
	canonicalWS, err := filepath.EvalSymlinks(filepath.Join(tmp, "ws"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"allow_root": true, "goal": "Создай hello.txt", "model": "qwen2",
		"workspace": canonicalWS, "max_iterations": 6, "timeout_sec": 60,
		"permissions": map[string]bool{"workspace_write": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	startBody := string(body)
	w1 := httptest.NewRecorder()
	s.handleAgentStart(w1, httptest.NewRequest("POST", "/api/agent/start", strings.NewReader(startBody)))
	if w1.Code != 200 || !strings.Contains(w1.Body.String(), `"awaiting_approval"`) {
		t.Fatalf("expected awaiting_approval SSE, got %d: %s", w1.Code, w1.Body.String())
	}

	runs, err := s.listAgentRuns()
	if err != nil || len(runs) != 1 {
		t.Fatalf("persisted run missing: %v %+v", err, runs)
	}
	runID := runs[0]["id"].(string)
	persisted, err := s.loadAgentRun(runID)
	if err != nil || persisted.PendingApproval == nil || persisted.PendingApproval.Tool != "write_file" {
		t.Fatalf("pending approval not persisted: %+v", persisted)
	}

	bad, _ := json.Marshal(map[string]string{"run_id": runID, "approval_id": persisted.PendingApproval.ID, "decision": "allow_all"})
	refusedApproval := httptest.NewRecorder()
	s.handleAgentApprove(refusedApproval, httptest.NewRequest("POST", "/api/agent/approve", bytes.NewReader(bad)))
	if refusedApproval.Code != 400 {
		t.Fatalf("invalid decision: %d", refusedApproval.Code)
	}
	record := filepath.Join(s.agentRunsDir(), runID+".json")
	dataBefore, e := os.ReadFile(record)
	if e != nil {
		t.Fatal(e)
	}
	tampered := bytes.ReplaceAll(dataBefore, []byte("hello.txt"), []byte("other.txt"))
	if e = os.WriteFile(record, tampered, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = s.loadTrustedRun(runID); e == nil {
		t.Fatal("modified action accepted")
	}
	if e = os.WriteFile(record, dataBefore, 0600); e != nil {
		t.Fatal(e)
	}
	// Approve step once -> executes write_file and completes finish_task
	approveBody, _ := json.Marshal(map[string]string{
		"run_id":      runID,
		"approval_id": persisted.PendingApproval.ID,
		"decision":    "once",
	})
	w2 := httptest.NewRecorder()
	s.handleAgentApprove(w2, httptest.NewRequest("POST", "/api/agent/approve", bytes.NewReader(approveBody)))
	if w2.Code != 200 || !strings.Contains(w2.Body.String(), `"completed"`) {
		t.Fatalf("approve did not complete run: %d %s", w2.Code, w2.Body.String())
	}
	replayed := httptest.NewRecorder()
	s.handleAgentApprove(replayed, httptest.NewRequest("POST", "/api/agent/approve", bytes.NewReader(approveBody)))
	if replayed.Code != 409 {
		t.Fatal("replayed approval")
	}
	doneRun, _ := s.loadAgentRun(runID)
	if doneRun.Status != "completed" || len(doneRun.Steps) != 3 {
		t.Fatalf("unexpected final run state: %+v", doneRun)
	}
}

func TestSignedGitHubUpdaterAndRollback(t *testing.T) {
	tmp := t.TempDir()
	targetInstall := filepath.Join(tmp, "install")
	_ = os.MkdirAll(targetInstall, 0700)
	_ = os.WriteFile(filepath.Join(targetInstall, "version.txt"), []byte("0.5.1-old"), 0600)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Build a valid signed update ZIP
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, _ := zw.Create("version.txt")
	_, _ = fw.Write([]byte("0.5.10-new"))
	_ = zw.Close()
	zipBytes := zipBuf.Bytes()
	zipSum := sha256.Sum256(zipBytes)
	zipSHA := hex.EncodeToString(zipSum[:])

	tamperSig := false
	tamperSHA := false
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plat := os.Getenv("GOOS")
		if plat == "" {
			plat = "darwin-arm64"
		}
		manifest := ReleaseManifest{
			Repo:        "gusev1alex/LocalAIStudio",
			Version:     "0.5.10",
			PublishedAt: "2026-12-30T21:00:00Z",
			Notes:       "Signed test release",
			Assets: map[string]ReleaseAssetPin{
				"darwin-arm64":  {Name: "app.zip", URL: srv.URL + "/dl/app.zip", Size: int64(len(zipBytes)), SHA256: zipSHA},
				"windows-amd64": {Name: "app.zip", URL: srv.URL + "/dl/app.zip", Size: int64(len(zipBytes)), SHA256: zipSHA},
			},
		}
		if tamperSHA {
			a := manifest.Assets["darwin-arm64"]
			a.SHA256 = strings.Repeat("0", 64)
			manifest.Assets["darwin-arm64"] = a
			manifest.Assets["windows-amd64"] = a
		}
		mb, _ := json.Marshal(manifest)
		sig := ed25519.Sign(priv, mb)
		if tamperSig {
			sig[0] ^= 0xff
		}
		switch r.URL.Path {
		case "/repos/gusev1alex/LocalAIStudio/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.5.10",
				"assets": []map[string]any{
					{"name": "release-manifest.json", "browser_download_url": srv.URL + "/dl/release-manifest.json", "size": len(mb)},
					{"name": "release-manifest.json.sig", "browser_download_url": srv.URL + "/dl/release-manifest.json.sig", "size": 128},
				},
			})
		case "/dl/release-manifest.json":
			_, _ = w.Write(mb)
		case "/dl/release-manifest.json.sig":
			_, _ = w.Write([]byte(hex.EncodeToString(sig)))
		case "/dl/app.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	s := Studio{
		data: filepath.Join(tmp, "data"),
		updater: updaterState{
			testAPIBase: srv.URL,
			testPubKey:  pub,
		},
	}
	_ = os.MkdirAll(s.data, 0700)

	// 1. Default disabled -> check must refuse network
	if _, err := s.checkGitHubRelease(context.Background()); err == nil {
		t.Fatal("updater checked while disabled by default")
	}

	// 2. Enable opt-in, test tampered signature rejection
	_ = s.saveUpdaterConfig(UpdaterConfig{Enabled: true})
	tamperSig = true
	if _, err := s.checkGitHubRelease(context.Background()); err == nil {
		t.Fatal("accepted invalid Ed25519 signature")
	}
	tamperSig = false

	// 3. Valid signature, tampered archive SHA-256 rejection
	tamperSHA = true
	if _, err := s.checkGitHubRelease(context.Background()); err != nil {
		t.Fatalf("manifest check failed: %v", err)
	}
	if _, err := s.applyVerifiedUpdate(context.Background()); err == nil {
		t.Fatal("accepted archive with mismatched SHA-256")
	}
	tamperSHA = false

	// 4. Valid check + atomic apply + atomic rollback
	chk, err := s.checkGitHubRelease(context.Background())
	if err != nil || chk["update_available"] != true {
		t.Fatalf("valid check failed: %v %+v", err, chk)
	}
	if _, err := s.applyVerifiedUpdate(context.Background()); err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if b, e := os.ReadFile(s.cachedZip()); e != nil || !bytes.Equal(b, zipBytes) {
		t.Fatal("verified ZIP not cached")
	}
	if b, e := os.ReadFile(filepath.Join(targetInstall, "version.txt")); e != nil || string(b) != "0.5.1-old" {
		t.Fatal("download changed live client")
	}
	if s.loadUpdaterConfig().Ready != "0.5.10" {
		t.Fatal("update not ready")
	}
	// The real exchange and rollback run in TestIsolatedUpdateHelper.
}
func fixtureLoader(t *testing.T, root, mc string) {
	id := "fabric-loader-" + loader26 + "-" + mc
	dir := filepath.Join(root, "versions", id)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(map[string]string{"id": id, "inheritsFrom": mc, "mainClass": "net.fabricmc.loader.impl.launch.knot.KnotClient"})
	if e := os.WriteFile(filepath.Join(dir, id+".json"), b, 0600); e != nil {
		t.Fatal(e)
	}
}
func TestOfflineFabric(t *testing.T) {
	if os.Getenv("STUDIO_TEST_FABRIC") != "1" {
		t.Skip("requires pre-existing local cache")
	}
	dir := t.TempDir()
	r, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if _, e := fabricSources(r, "studio_demo", "hello", "Привет!"); e != nil {
		t.Fatal(e)
	}
	m, _, e := buildFabric(context.Background(), r, "studio_demo")
	if e != nil {
		t.Fatal(e)
	}
	t.Log(m)
	game := t.TempDir()
	t.Setenv("LOCALAI_MINECRAFT_DIR", game)
	s := Studio{home: dir}
	os.WriteFile(filepath.Join(game, "launcher_profiles.json"), []byte(`{"profiles":{}}`), 0600)
	p := m["jar_path"].(string)
	if _, e := s.installMinecraftMod(dir, p, mc26, "fabric", false); e == nil {
		t.Fatal("missing loader accepted")
	}
	fixtureLoader(t, game, mc26)
	v, e := s.installMinecraftMod(dir, p, mc26, "fabric", false)
	if e != nil {
		t.Fatal(e)
	}
	t.Log(v)
	api, e := os.ReadFile(filepath.Join(game, v["fabric_api"].(string)))
	if e != nil || digest(string(api)) != fabricAPIHash {
		t.Fatal("missing API", e)
	}
	if _, e := s.installMinecraftMod(dir, p, mc26, "fabric", false); e == nil {
		t.Fatal("replaced existing profile")
	}
}

func TestOfficial26(t *testing.T) {
	if os.Getenv("STUDIO_TEST_METADATA") != "1" {
		t.Skip("requires metadata access")
	}
	d := t.TempDir()
	t.Setenv("LOCALAI_MINECRAFT_DIR", d)
	s := Studio{home: d, data: d}
	m, e := s.queryOfficialManifest(context.Background(), mc26, "fabric", false)
	if e != nil {
		t.Fatal(e)
	}
	t.Log(m)
	if m["loader_version"] != loader26 {
		t.Fatal("loader mismatch")
	}
}
