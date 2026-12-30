package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScopedOperations(t *testing.T) {
	d := t.TempDir()
	r, e := os.OpenRoot(d)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	for _, p := range []string{"../a", ".env.local", "dir/.git/config", "credentials.txt", "id_ed25519", "file:stream", "./a", "dir\\foo"} {
		if insertBytes(r, p, []byte("x"), "") == nil {
			t.Fatal(p)
		}
	}
	for _, p := range []string{"a.py", "src/b.py"} {
		if e := insertBytes(r, p, []byte("print(1)"), ""); e != nil {
			t.Fatal(e)
		}
	}
	if insertBytes(r, "a.py", []byte("print(9)"), "") == nil {
		t.Fatal("clobbered")
	}
	a := json.RawMessage(`{"path":"a.py","before":"1","after":"2"}`)
	if v, _, e := changeFile(r, "diff_file", a, ""); e != nil || !strings.Contains(v, "+2") {
		t.Fatal(e, v)
	}
	if _, _, e := changeFile(r, "patch_file", a, ""); e == nil {
		t.Fatal("unapproved edit")
	}
	if _, _, e := changeFile(r, "patch_file", a, digest("print(1)")); e != nil {
		t.Fatal(e)
	}
	if _, _, e := changeFile(r, "delete_file", a, digest("print(1)")); e == nil {
		t.Fatal("stale delete")
	}
	if _, _, e := inspectFiles(r, "search_files", json.RawMessage(`{"query":"print"}`)); e != nil {
		t.Fatal(e)
	}
	for _, args := range []string{`{"program":"python3","args":["-c","pass"]}`, `{"program":"gradle","args":["build"]}`, `{"program":"javac","args":["@injected"]}`} {
		if _, _, e := checkedCommand(context.Background(), r, json.RawMessage(args)); e == nil {
			t.Fatal(args)
		}
	}
	if _, e := resolveAllowedExecutable(d, "python3"); e == nil {
		if _, _, e := checkedCommand(context.Background(), r, json.RawMessage(`{"program":"python3","args":["-m","py_compile","a.py","src/b.py"]}`)); e != nil {
			t.Fatal(e)
		}
	}
	if _, _, e := changeFile(r, "delete_file", a, digest("print(2)")); e != nil {
		t.Fatal(e)
	}
	outside := filepath.Join(t.TempDir(), "target")
	os.WriteFile(outside, []byte("private"), 0600)
	if e := os.Link(outside, filepath.Join(d, "hard")); e == nil {
		if _, e := readText(r, "hard"); e == nil {
			t.Fatal("hard link")
		}
	}
	if e := os.Symlink(filepath.Dir(outside), filepath.Join(d, "redirect")); e == nil {
		if insertBytes(r, "redirect/escape", []byte("x"), "") == nil {
			t.Fatal("escaped")
		}
	}
	if _, e := parseAgentCall(`{"tool":"write_file","args":{"path":"a","Path":"b"}}`); e == nil {
		t.Fatal("ambiguous action")
	}
	grant := AgentRun{Permissions: AgentPermissions{SafeExec: true, WorkspaceWrite: true, ExternalInstall: true, NetworkOfficial: true, ComputerUse: true}, root: r}
	for _, tool := range []string{"run_command", "minecraft_install_mod", "minecraft_launch_profile", "minecraft_official_manifest", "computer_act_window", "patch_file", "delete_file"} {
		if _, _, _, ask := requiredPermissionForTool(&grant, tool, a); !ask {
			t.Fatal(tool)
		}
	}
}
func TestAgentPauseAndCancel(t *testing.T) {
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := Studio{data: filepath.Join(d, "data"), home: d, gate: make(chan struct{}, 1)}
	r := AgentRun{ID: "run-test", MaxIterations: 4, TimeoutSec: 30, Workspace: d}
	s.agent.llmHook = func(ctx context.Context, _ string, _ []Message) (string, error) {
		s.handleAgentStop(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/agent/stop?pause=1", nil))
		return `{"tool":"update_plan","args":{"steps":[{"title":"pause"}]}}`, nil
	}
	if e := s.bindRoot(&r, true); e != nil {
		t.Fatal(e)
	}
	defer r.root.Close()
	s.driveAgentStream(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), &r)
	if r.Status != "paused" {
		t.Fatal(r.Status)
	}
	s.agent.llmHook = func(ctx context.Context, _ string, _ []Message) (string, error) {
		s.handleAgentStop(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/agent/stop", nil))
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
			t.Fatal("not stopped")
		}
		return "", nil
	}
	s.handleAgentResume(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/agent/resume", strings.NewReader(`{"run_id":"run-test"}`)))
	saved, e := s.loadAgentRun(r.ID)
	if e != nil || saved.Status != "stopped" {
		t.Fatal(e, saved)
	}
}
func TestArchiveBoundaries(t *testing.T) {
	for _, name := range []string{"../untrusted", "/abs", "a\\b", "x:stream", "file", "a/../b"} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		z.Create("file")
		z.Create(name)
		z.Close()
		if extractSafeZipBytes(b.Bytes(), t.TempDir()) == nil {
			t.Fatal(name)
		}
	}
	s := Studio{data: t.TempDir()}
	s.saveUpdaterConfig(UpdaterConfig{Enabled: true, AvailableVersion: "0.6.1", Manifest: &ReleaseManifest{}, TargetDir: t.TempDir(), RollbackPath: t.TempDir()})
	if _, e := s.applyVerifiedUpdate(context.Background()); e == nil {
		t.Fatal("trusted unsigned cache")
	}
	if e := s.requestInstall(false, true, "0.5.0"); e == nil {
		t.Fatal("external rollback")
	}
}

func TestCompletionNeedsEvidence(t *testing.T) {
	r, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	run := &AgentRun{root: r, Goal: "Change RATE in a.py and b.py. Check both with py_compile."}
	edit := func(p string) {
		args, _ := json.Marshal(map[string]string{"path": p})
		run.Steps = append(run.Steps, AgentStep{Tool: "write_file", Args: args})
	}
	edit("b.py")
	if evidenceGap(run, "Verified both with py_compile") == "" {
		t.Fatal("missing a.py")
	}
	edit("a.py")
	if evidenceGap(run, "Verified both with py_compile") == "" {
		t.Fatal("missing compile")
	}
	run.Steps = append(run.Steps, AgentStep{Tool: "run_command", Args: json.RawMessage(`{"program":"python3","args":["-m","py_compile","a.py","b.py"]}`)})
	if g := evidenceGap(run, ""); g != "" {
		t.Fatal(g)
	}
	edit("b.py")
	if evidenceGap(run, "") == "" {
		t.Fatal("stale check")
	}
}
