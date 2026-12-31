package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testProject(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	real, e := filepath.EvalSymlinks(dir)
	if e != nil {
		t.Fatal(e)
	}
	r, e := os.OpenRoot(real)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { r.Close() })
	return r, real
}
func putProjectFile(t *testing.T, r *os.Root, p, s string) {
	t.Helper()
	if e := r.WriteFile(p, []byte(s), 0600); e != nil {
		t.Fatal(e)
	}
}
func TestProjectCheckArgumentPolicy(t *testing.T) {
	r, _ := testProject(t)
	for _, raw := range []string{`{"program":"go","args":["test","./..."]}`, `{"program":"go","args":["build","."]}`, `{"program":"python3","args":["-m","unittest","discover"]}`, `{"program":"node","args":["--test"]}`} {
		if _, e := parseProjectCheck(r, json.RawMessage(raw)); e != nil {
			t.Fatalf("valid: %s %v", raw, e)
		}
	}
	for _, raw := range []string{`{"program":"sh","args":["-c","echo"]}`, `{"program":"go","args":["run","."]}`, `{"program":"go","args":["test","-exec=sh"]}`, `{"program":"go","args":["test","./../outside"]}`, `{"program":"go","args":["test","./..."],"cwd":".."}`, `{"program":"python3","args":["-c","print(1)"]}`, `{"program":"node","args":["--test","--import=foo.js"]}`, `{"program":"go","PROGRAM":"sh","args":["test","."]}`, `{"program":"go","args":["test","."],"env":{"HOME":"/"}}`} {
		if _, e := parseProjectCheck(r, json.RawMessage(raw)); e == nil {
			t.Fatalf("accepted: %s", raw)
		}
	}
}
func TestStageProjectExcludesPrivateAndLinkedFiles(t *testing.T) {
	r, dir := testProject(t)
	putProjectFile(t, r, "go.mod", "module fixture\n")
	putProjectFile(t, r, "main.go", "package main\n")
	putProjectFile(t, r, ".env", "TEST=1")
	putProjectFile(t, r, "config.json", `{"password":"fixture-nope"}`)
	putProjectFile(t, r, "blob.bin", "secret")
	outside := filepath.Join(t.TempDir(), "sample.go")
	if e := os.WriteFile(outside, []byte("package outside"), 0600); e != nil {
		t.Fatal(e)
	}
	_ = os.Symlink(outside, filepath.Join(dir, "linked.go"))
	_ = os.Link(outside, filepath.Join(dir, "hard.go"))
	stage := t.TempDir()
	res, e := stageProject(context.Background(), r, stage)
	if e != nil || res.Files != 2 {
		t.Fatalf("%+v %v", res, e)
	}
	for _, p := range []string{".env", "config.json", "blob.bin", "linked.go", "hard.go"} {
		if _, e = os.Stat(filepath.Join(stage, p)); !os.IsNotExist(e) {
			t.Fatalf("staged forbidden file %s", p)
		}
	}
}
func TestProjectCheckGoServiceSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS isolated runner")
	}
	if _, e := trustedProjectExecutable("go"); e != nil {
		t.Skip(e)
	}
	r, dir := testProject(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if e := os.WriteFile(outside, []byte("fixture private content"), 0600); e != nil {
		t.Fatal(e)
	}
	putProjectFile(t, r, "go.mod", "module test-service\n\ngo 1.22\n")
	putProjectFile(t, r, "main.go", `package main
import("net/http";"io")
func handler(w http.ResponseWriter,r *http.Request){io.WriteString(w,"hello")}
func main(){http.ListenAndServe(":8080",http.HandlerFunc(handler))}
`)
	// Real Go test runs inside the Seatbelt sandbox and attempts forbidden
	// host I/O using a fixture-only file. Local HTTP handler uses recorder, not
	// a listening socket, because networking is prohibited by design.
	source := `package main
import("testing";"os";"net/http/httptest";"net";"time")
func TestHandler(t *testing.T){w:=httptest.NewRecorder();handler(w,httptest.NewRequest("GET","/",nil));if w.Body.String()!="hello"{t.Fatal(w.Body.String())}}
func TestIsolation(t *testing.T){
    if _,e:=os.ReadFile(OUTSIDE);e==nil{t.Fatal("outside read succeeded")}
    if e:=os.WriteFile(OUTSIDE,[]byte("bad"),0600);e==nil{t.Fatal("outside write succeeded")}
    if e:=os.WriteFile(ORIGINAL,[]byte("bad"),0600);e==nil{t.Fatal("original write succeeded")}
    if e:=os.WriteFile("generated.txt",[]byte("scratch"),0600);e!=nil{t.Fatal(e)}
    if c,e:=net.Listen("tcp","127.0.0.1:0");e==nil{c.Close();t.Fatal("network bind succeeded")}
    if c,e:=net.DialTimeout("tcp","127.0.0.1:9",100*time.Millisecond);e==nil{c.Close();t.Fatal("network connect succeeded")}
}
`
	o, _ := json.Marshal(outside)
	p, _ := json.Marshal(filepath.Join(dir, "main.go"))
	source = strings.ReplaceAll(strings.ReplaceAll(source, "OUTSIDE", string(o)), "ORIGINAL", string(p))
	putProjectFile(t, r, "main_test.go", source)
	out, code, e := runProjectCheck(context.Background(), r, json.RawMessage(`{"program":"go","args":["test","./..."]}`))
	if e != nil || code != 0 {
		t.Fatalf("isolated service test %d: %v\n%s", code, e, out)
	}
	if _, e := os.Stat(filepath.Join(dir, "generated.txt")); !os.IsNotExist(e) {
		t.Fatal("scratch write reached original")
	}
	b, e := os.ReadFile(outside)
	if e != nil || string(b) != "fixture private content" {
		t.Fatal("outside file changed")
	}
	t.Log(out)
}
func TestGitInspectionPolicyAndReal(t *testing.T) {
	r, dir := testProject(t)
	if e := os.Mkdir(filepath.Join(dir, ".git"), 0700); e != nil {
		t.Fatal(e)
	}
	putProjectFile(t, r, "main.go", "package main\n")
	for _, raw := range []string{`{"action":"push"}`, `{"action":"diff","path":"../outside"}`, `{"action":"diff","path":".git/config"}`, `{"action":"log","path":"main.go"}`} {
		if _, e := parseGitInspect(r, json.RawMessage(raw)); e == nil {
			t.Fatal("accepted " + raw)
		}
	}
	if runtime.GOOS != "darwin" {
		t.Skip("macOS isolated runner")
	}
	git, e := trustedProjectExecutable("git")
	if e != nil {
		t.Skip(e)
	}
	c := exec.Command(git, "init", "-q", dir)
	if b, e := c.CombinedOutput(); e != nil {
		t.Fatalf("fixture git init %v %s", e, b)
	}
	c = exec.Command(git, "-C", dir, "add", "main.go")
	if b, e := c.CombinedOutput(); e != nil {
		t.Fatalf("fixture git add %v %s", e, b)
	}
	out, code, e := runGitInspect(context.Background(), r, json.RawMessage(`{"action":"status"}`))
	if e != nil || code != 0 || !strings.Contains(out, "main.go") {
		t.Fatalf("git status %d %v %s", code, e, out)
	}
	t.Log(out)
}

func TestAgentCodingEndToEndApprovals(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS isolated runner")
	}
	if _, e := trustedProjectExecutable("go"); e != nil {
		t.Skip(e)
	}
	root, dir := testProject(t)
	data := t.TempDir()
	s := Studio{home: filepath.Dir(dir), data: data, gate: make(chan struct{}, 1), models: []Model{{ID: "fixture-agent", Name: "Fixture agent", Kind: "chat"}}}
	replies := []map[string]any{
		{"tool": "update_plan", "args": map[string]any{"steps": []PlanStep{{Title: "Write service", Status: "in_progress"}, {Title: "Test and build", Status: "pending"}}}},
		{"tool": "write_file", "args": map[string]string{"path": "go.mod", "content": "module fixture-agent\n\ngo 1.22\n"}},
		{"tool": "write_file", "args": map[string]string{"path": "main.go", "content": "package main\nimport(\"net/http\";\"io\")\nfunc handler(w http.ResponseWriter,r *http.Request){io.WriteString(w,\"ok\")}\nfunc main(){http.ListenAndServe(\":8080\",http.HandlerFunc(handler))}\n"}},
		{"tool": "write_file", "args": map[string]string{"path": "main_test.go", "content": "package main\nimport(\"testing\";\"net/http/httptest\")\nfunc TestHandler(t *testing.T){w:=httptest.NewRecorder();handler(w,httptest.NewRequest(\"GET\",\"/\",nil));if w.Body.String()!=\"ok\"{t.Fatal(w.Body.String())}}\n"}},
		{"tool": "project_check", "args": map[string]any{"program": "go", "args": []string{"test", "./..."}}},
		{"tool": "project_check", "args": map[string]any{"program": "go", "args": []string{"build", "."}, "output": "bin/service"}},
		{"tool": "update_plan", "args": map[string]any{"steps": []PlanStep{{Title: "Write service", Status: "done"}, {Title: "Test and build", Status: "done"}}}},
		{"tool": "finish_task", "args": map[string]string{"summary": "Tests passed; build passed; executable exported.", "status": "completed"}},
	}
	i := 0
	s.agent.llmHook = func(ctx context.Context, model string, msgs []Message) (string, error) {
		if i >= len(replies) {
			t.Fatal("too many turns")
		}
		b, e := json.Marshal(replies[i])
		i++
		return string(b), e
	}
	body, _ := json.Marshal(map[string]any{"allow_root": true, "goal": "Create a Go service. Run go test and go build. Export binary.", "model": "fixture-agent", "workspace": dir, "max_iterations": 20, "timeout_sec": 120, "permissions": map[string]bool{"workspace_write": true}})
	w := httptest.NewRecorder()
	s.handleAgentStart(w, httptest.NewRequest("POST", "/api/agent/start", bytes.NewReader(body)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "approval_required") {
		t.Fatalf("start %d %s", w.Code, w.Body.String())
	}
	runs, e := s.listAgentRuns()
	if e != nil || len(runs) != 1 {
		t.Fatal(e, runs)
	}
	id := runs[0]["id"].(string)
	load := func() *AgentRun {
		run, e := s.loadAgentRun(id)
		if e != nil {
			t.Fatal(e)
		}
		return run
	}
	approve := func(run *AgentRun, decision string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]string{"run_id": id, "approval_id": run.PendingApproval.ID, "decision": decision})
		w := httptest.NewRecorder()
		s.handleAgentApprove(w, httptest.NewRequest("POST", "/api/agent/approve", bytes.NewReader(b)))
		return w
	}
	run := load()
	if run.PendingApproval == nil || run.PendingApproval.Tool != "project_check" || !strings.Contains(run.PendingApproval.Summary, `["go","test","./..."]`) {
		t.Fatalf("wrong approval %+v", run.PendingApproval)
	}
	if _, e := root.Stat("bin/service"); !os.IsNotExist(e) {
		t.Fatal("artifact existed before approval")
	}
	if w = approve(run, "scope"); w.Code != 400 {
		t.Fatalf("bulk process approval accepted %d", w.Code)
	}
	if w = approve(run, "once"); w.Code != 200 || !strings.Contains(w.Body.String(), "approval_required") {
		t.Fatalf("test step %d %s", w.Code, w.Body.String())
	}
	run = load()
	if run.PendingApproval == nil || !strings.Contains(run.PendingApproval.Summary, "bin/service") {
		t.Fatalf("build approval missing %+v", run)
	}
	if _, e := root.Stat("bin/service"); !os.IsNotExist(e) {
		t.Fatal("artifact created before build approval")
	}
	if w = approve(run, "once"); w.Code != 200 || !strings.Contains(w.Body.String(), `"completed"`) {
		t.Fatalf("build step %d %s", w.Code, w.Body.String())
	}
	run = load()
	if run.Status != "completed" {
		t.Fatalf("run status %s error %s", run.Status, run.Error)
	}
	f, e := root.Open("bin/service")
	if e != nil {
		t.Fatal(e)
	}
	st, e := f.Stat()
	f.Close()
	if e != nil || st.Size() < 1000 || st.Mode().Perm()&0100 == 0 {
		t.Fatal("invalid executable")
	}
	b, e := root.ReadFile("bin/service")
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(b)
	if !strings.Contains(run.Steps[5].Output, hex.EncodeToString(sum[:])) || !strings.Contains(run.Steps[5].Output, `"executed":false`) {
		t.Fatalf("report missing exact binary result %s", run.Steps[5].Output)
	}
	if _, e := parseProjectCheck(root, json.RawMessage(`{"program":"go","args":["build","."],"output":"bin/service"}`)); e == nil {
		t.Fatal("overwrite accepted")
	}
	t.Logf("service: %d bytes, SHA256 %x; %d recorded steps", st.Size(), sum, len(run.Steps))
}

func TestAgentProjectEvidenceAndContext(t *testing.T) {
	r, _ := testProject(t)
	run := &AgentRun{root: r, Goal: "Create service. Run go test and go build."}
	run.Steps = append(run.Steps, AgentStep{Tool: "write_file", Args: json.RawMessage(`{"path":"main.go"}`)})
	if evidenceGap(run, "") == "" {
		t.Fatal("unverified project accepted")
	}
	run.Steps = append(run.Steps, AgentStep{Tool: "project_check", Args: json.RawMessage(`{"program":"go","args":["test","./..."]}`)}, AgentStep{Tool: "project_check", Args: json.RawMessage(`{"program":"go","args":["build","."]}`)})
	if g := evidenceGap(run, "Tests passed; build passed"); g != "" {
		t.Fatal(g)
	}
	run.Steps = append(run.Steps, AgentStep{Tool: "patch_file", Args: json.RawMessage(`{"path":"main.go"}`)})
	if evidenceGap(run, "") == "" {
		t.Fatal("stale build/test accepted")
	}
	s := Studio{}
	if _, _, e := s.executeAgentTool(context.Background(), run, "project_check", json.RawMessage(`{"program":"go","args":["test","./..."]}`)); e == nil {
		t.Fatal("direct unapproved process accepted")
	}
	out, code, e := s.executeAgentTool(context.Background(), run, "finish_task", json.RawMessage(`{"summary":"Проверки не выполнены, нужен Go","status":"partial"}`))
	if e != nil || code != 0 || run.Status != "paused" || !strings.Contains(out, `"completed":false`) {
		t.Fatal("partial result not recorded", out, e)
	}
	// Long tool results must not discard the original goal on a small model.
	ms := []Message{{Role: "system", Content: agentSystemPrompt(".", false, "write service")}, {Role: "user", Content: "Original precise user goal"}, {Role: "assistant", Content: `{"tool":"read_file","args":{"path":"file.go"}}`}, {Role: "user", Content: strings.Repeat("данные ", 4000) + "END ERROR"}}
	compact, e := compactAgentContext(ms, 2048, 512)
	if e != nil {
		t.Fatal(e)
	}
	if compact[0].Content != ms[0].Content || compact[1].Content != ms[1].Content || !strings.Contains(compact[len(compact)-1].Content, "END ERROR") || tokenEstimate(compact) > 2048-512-64 {
		t.Fatal("context budget/goal lost")
	}
}

func TestAgentMalformedArgsDoNotAskApproval(t *testing.T) {
	root, dir := testProject(t)
	s := Studio{home: filepath.Dir(dir), data: t.TempDir(), gate: make(chan struct{}, 1), models: []Model{{ID: "fixture", Kind: "chat"}}}
	i := 0
	s.agent.llmHook = func(ctx context.Context, model string, msgs []Message) (string, error) {
		i++
		switch i {
		case 1:
			return `{"tool":"write_file","args":{}}`, nil
		case 2:
			if !strings.Contains(msgs[len(msgs)-1].Content, "Invalid write_file args") {
				t.Fatal("no schema retry hint")
			}
			return `{"tool":"write_file","args":{"path":"hello.txt","content":"hello"}}`, nil
		default:
			return `{"tool":"finish_task","args":{"summary":"created"}}`, nil
		}
	}
	body, _ := json.Marshal(map[string]any{"allow_root": true, "goal": "Create hello.txt", "model": "fixture", "workspace": dir, "max_iterations": 6, "timeout_sec": 60})
	w := httptest.NewRecorder()
	s.handleAgentStart(w, httptest.NewRequest("POST", "/api/agent/start", bytes.NewReader(body)))
	runs, e := s.listAgentRuns()
	if e != nil || len(runs) != 1 {
		t.Fatal(e)
	}
	run, e := s.loadAgentRun(runs[0]["id"].(string))
	if e != nil {
		t.Fatal(e)
	}
	if i != 2 || run.PendingApproval == nil || !strings.Contains(string(run.PendingApproval.Args), "hello.txt") || len(run.Steps) != 1 || run.Steps[0].ExitCode == 0 {
		t.Fatalf("invalid args prompted user %+v", run)
	}
	if _, e = root.Stat("hello.txt"); !os.IsNotExist(e) {
		t.Fatal("wrote before approval")
	}
	for _, args := range []string{`{"path":"file.txt"}`, `{"path":"../escape","content":"x"}`, `{"path":"file.txt","content":null}`, `{"path":"file.txt","content":"x","before":"x"}`} {
		if e := preflightAgentTool(&AgentRun{root: root}, agentCall{Tool: "write_file", Args: json.RawMessage(args)}); e == nil {
			t.Fatalf("unvalidated %s", args)
		}
	}
}

func TestProjectCheckPythonAndNodeIfAvailable(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS isolated runner")
	}
	for _, fixture := range []struct{ program, path, source, request string }{
		{"python3", "test_sample.py", "import unittest\nclass Test(unittest.TestCase):\n def test_value(self): self.assertEqual(1+1,2)\n", `{"program":"python3","args":["-m","unittest","discover"]}`},
		{"node", "sample.test.js", "const test=require('node:test');const assert=require('node:assert/strict');test('sum',()=>assert.equal(1+1,2));\n", `{"program":"node","args":["--test"]}`},
	} {
		t.Run(fixture.program, func(t *testing.T) {
			if _, e := trustedProjectExecutable(fixture.program); e != nil {
				t.Skip(e)
			}
			r, _ := testProject(t)
			putProjectFile(t, r, fixture.path, fixture.source)
			out, code, e := runProjectCheck(context.Background(), r, json.RawMessage(fixture.request))
			if e != nil || code != 0 {
				t.Fatalf("%d %v %s", code, e, out)
			}
			t.Log(out)
		})
	}
}
