package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type hfTestTransport func(*http.Request) (*http.Response, error)

func (f hfTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func hfJSONResponse(data string, headers http.Header) *http.Response {
	return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader(data))}
}

const hfTestRepo = "example/Mini-Instruct-GGUF"

var hfTestRevision = strings.Repeat("a", 40)
var hfTestData = []byte("GGUF test content, not a runnable model")
var hfTestSHA = fmt.Sprintf("%x", sha256.Sum256(hfTestData))

func hfTestMetadata(gated string) string {
	var files []string
	file := func(name string, size int, sha string) string {
		return fmt.Sprintf(`{"rfilename":%q,"size":%d,"lfs":{"size":%d,"sha256":%q}}`, name, size, size, sha)
	}
	files = append(files, file("quant/Mini.Q4_K_M.gguf", len(hfTestData), hfTestSHA), file("Mini.Q5_K_M.gguf", len(hfTestData), hfTestSHA), file("Mini.Q6_K-00001-of-00002.gguf", len(hfTestData), hfTestSHA), file("mmproj-F16.gguf", len(hfTestData), hfTestSHA), file("adapter.gguf", len(hfTestData), hfTestSHA), file("NoHash.Q4.gguf", len(hfTestData), ""), file("../attack.gguf", len(hfTestData), hfTestSHA), file("model.safetensors", len(hfTestData), hfTestSHA), file("model.onnx", len(hfTestData), hfTestSHA))
	return fmt.Sprintf(`{"id":%q,"sha":%q,"private":false,"gated":%s,"tags":["gguf"],"pipeline_tag":"text-generation","siblings":[%s]}`, hfTestRepo, hfTestRevision, gated, strings.Join(files, ","))
}
func mockHFRepo(t *testing.T, gated string) *hfAPI {
	t.Helper()
	return &hfAPI{client: &http.Client{Transport: hfTestTransport(func(r *http.Request) (*http.Response, error) {
		if !hfAPIURL(r.URL) || r.Method != "GET" || r.URL.Query().Get("blobs") != "true" || r.Header.Get("Authorization") != "" {
			t.Errorf("bad HF request: %s %s", r.Method, r.URL)
		}
		if r.URL.Path != "/api/models/"+hfTestRepo && r.URL.Path != "/api/models/"+hfTestRepo+"/revision/"+hfTestRevision {
			t.Errorf("wrong exact repository/version %q", r.URL.Path)
		}
		return hfJSONResponse(hfTestMetadata(gated), nil), nil
	})}}
}
func TestHFSearchPagination(t *testing.T) {
	var hits int
	client := hfAPI{client: &http.Client{Transport: hfTestTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		q := r.URL.Query()
		if !hfAPIURL(r.URL) || r.URL.Path != "/api/models" || q.Get("search") != "Qwen / test" || q.Get("filter") != "gguf" || q.Get("limit") != hfPageSize || r.Header.Get("Authorization") != "" {
			t.Fatalf("bad search: %s", r.URL)
		}
		h := make(http.Header)
		if hits == 1 {
			h.Set("Link", `<https://huggingface.co/api/models?cursor=abc%2B%2F%3D>; rel="next"`)
			if q.Get("cursor") != "" {
				t.Fatal("unexpected cursor")
			}
		} else if q.Get("cursor") != "abc+/=" {
			t.Fatal("lost opaque cursor")
		}
		return hfJSONResponse(`[{"id":"owner/one","pipeline_tag":"text-generation","downloads":42,"gated":false},{"id":"owner/two","gated":"manual"},{"id":"owner/private","private":true},{"id":"../bad"}]`, h), nil
	})}}
	p, e := client.search(context.Background(), "Qwen / test", "gguf", "")
	if e != nil || len(p.Models) != 2 || p.NextCursor != "abc+/=" || p.Models[0].Downloads != 42 || !p.Models[0].GGUF || !p.Models[1].Gated {
		t.Fatal(p, e)
	}
	p, e = client.search(context.Background(), "Qwen / test", "gguf", p.NextCursor)
	if e != nil || p.NextCursor != "" || hits != 2 {
		t.Fatal(p, e)
	}
	for _, link := range []string{`<http://huggingface.co/api/models?cursor=x>; rel="next"`, `<https://evil.example/api/models?cursor=x>; rel="next"`, `<https://huggingface.co/private?cursor=x>; rel="next"`, `<https://huggingface.co@evil.example/api/models?cursor=x>; rel="next"`} {
		h := http.Header{"Link": {link}}
		if hfNext(h) != "" {
			t.Fatal("accepted foreign cursor", link)
		}
	}
	if _, e = client.search(context.Background(), "q", "malicious", ""); e == nil {
		t.Fatal("unknown format accepted")
	}
}
func TestHFRepoFiles(t *testing.T) {
	a := mockHFRepo(t, "false")
	r, e := a.repo(context.Background(), hfTestRepo, "")
	if e != nil || r.ID != hfTestRepo || r.Revision != hfTestRevision || !r.GGUF || len(r.Files) != 9 {
		t.Fatal(r, e)
	}
	ready := 0
	for _, f := range r.Files {
		if f.Compatible {
			ready++
			if f.Estimate <= 0 || f.SHA != hfTestSHA || !(f.Quantization == "Q4_K_M" || f.Quantization == "Q5_K_M") {
				t.Fatal(f)
			}
		} else if f.Reason == "" {
			t.Fatal("missing reason", f)
		}
	}
	if ready != 2 {
		t.Fatalf("compatible=%d", ready)
	}
	a = mockHFRepo(t, `"auto"`)
	r, e = a.repo(context.Background(), hfTestRepo, "")
	if e != nil || !r.Gated {
		t.Fatal(r, e)
	}
	for _, f := range r.Files {
		if f.Compatible {
			t.Fatal("gated file accepted")
		}
	}
	for _, v := range []string{"foo/../secret", "https://huggingface.co/foo", "foo/%2e%2e", "foo//bar", "foo/../bar", "foo/bar/baz"} {
		if validHFRepo(v) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"../secret.gguf", "x/../y.gguf", "foo\\bar.gguf", "/etc/passwd", "x/%2e%2e.gguf", "x:bad.gguf", "x/?bad.gguf"} {
		if validHFFile(v) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"owner/foo", "gpt2", "owner/A.b-3"} {
		if !validHFRepo(v) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"quant/Q4_K_M.gguf", "model name.gguf", "модель.gguf"} {
		if !validHFFile(v) {
			t.Fatal(v)
		}
	}
	for input, want := range map[string]string{"Model-IQ4_XS.gguf": "IQ4_XS", "qwen7.Q8_0.gguf": "Q8_0", "Model-Q4_K_M.gguf": "Q4_K_M", "Model-TQ1_0.gguf": "TQ1_0", "model-fp16.gguf": "FP16"} {
		if got := hfQuant(input); got != want {
			t.Fatalf("%s: %s", input, got)
		}
	}
}
func TestHFImportAndDownloadIntegration(t *testing.T) {
	dir := t.TempDir()
	s := Studio{data: dir, llama: "missing", downloads: map[string]int64{}, downloadErr: map[string]string{}, models: []Model{{ID: "builtin", Kind: "chat"}}}
	s.hf.api = mockHFRepo(t, "false")
	m, e := s.importHF(context.Background(), hfTestRepo, hfTestRevision, "quant/Mini.Q4_K_M.gguf")
	if e != nil || !strings.HasPrefix(m.ID, "hf-") || m.Kind != "chat" || len(m.files) != 1 || m.Caps[0] != "chat" || !m.Remote {
		t.Fatal(m, e)
	}
	a := m.files[0]
	if a.SHA != hfTestSHA || a.URL != hfOrigin+"/"+hfTestRepo+"/resolve/"+hfTestRevision+"/quant/Mini.Q4_K_M.gguf" || filepath.Dir(m.Path) != hfPinDir(dir) || filepath.Base(m.Path) != m.ID+".gguf" {
		t.Fatal(a)
	}
	if got, err := s.find(m.ID); err != nil || got.Size != int64(len(hfTestData)) {
		t.Fatal(got, err)
	}
	if got := s.catalog(); len(got) != 2 || got[1].Status != "download" || !got[1].Remote {
		t.Fatal(got)
	}
	// Pretend the complete partial was downloaded previously. The real transfer
	// path must verify its checksum, atomically install it and remove .part.
	if e = os.WriteFile(a.partial(), hfTestData, 0600); e != nil {
		t.Fatal(e)
	}
	if e = s.transfer(context.Background(), a, func(int64) {}); e != nil {
		t.Fatal(e)
	}
	if e = s.checkPack(context.Background(), m); e != nil || !modelFile(m.Path) {
		t.Fatal(e)
	}
	if got := s.catalog(); !got[1].Installed || got[1].Remaining != 0 {
		t.Fatal(got)
	}
	// Duplicate import is idempotent and a different precision yields a new ID.
	old, e := s.importHF(context.Background(), hfTestRepo, hfTestRevision, "quant/Mini.Q4_K_M.gguf")
	if e != nil || old.ID != m.ID {
		t.Fatal(old, e)
	}
	variant, e := s.importHF(context.Background(), hfTestRepo, hfTestRevision, "Mini.Q5_K_M.gguf")
	if e != nil || variant.ID == m.ID {
		t.Fatal(variant, e)
	}
	if _, e = s.importHF(context.Background(), hfTestRepo, hfTestRevision, "model.safetensors"); e == nil {
		t.Fatal("unsupported load accepted")
	}
	if _, e = s.importHF(context.Background(), hfTestRepo, "main", "quant/Mini.Q4_K_M.gguf"); e == nil {
		t.Fatal("mutable revision accepted")
	}
	if _, e = s.importHF(context.Background(), hfTestRepo, hfTestRevision, "../attack.gguf"); e == nil {
		t.Fatal("traversal accepted")
	}
	// Load after restart. Persisted metadata cannot inject IDs or paths.
	s2 := Studio{data: dir}
	s2.loadHFModels()
	if ms := s2.allModels(); len(ms) != 2 {
		t.Fatal(ms)
	}
	if got, e := s2.find(m.ID); e != nil || got.files[0].URL != a.URL {
		t.Fatal(got, e)
	}
	// A valid but differently named pin file is ignored.
	b, e := os.ReadFile(filepath.Join(hfPinDir(dir), m.ID+".json"))
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(hfPinDir(dir), "hf-fake.json"), b, 0600); e != nil {
		t.Fatal(e)
	}
	s2.loadHFModels()
	if len(s2.allModels()) != 2 {
		t.Fatal("accepted fake pin")
	}
	// Authorization remains the common local UI boundary.
	s.addr = "127.0.0.1:12345"
	s.token = "t"
	req := httptest.NewRequest("GET", "http://"+s.addr+"/api/hf/repo?id="+url.QueryEscape(hfTestRepo), nil)
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("public HF endpoint: %d", w.Code)
	}
	req.AddCookie(&http.Cookie{Name: "localai", Value: s.token})
	w = httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// Exact handler response is a model, not an envelope.
	req = httptest.NewRequest("POST", "http://"+s.addr+"/api/hf/import", strings.NewReader(fmt.Sprintf(`{"repo":%q,"revision":%q,"file":"Mini.Q5_K_M.gguf"}`, hfTestRepo, hfTestRevision)))
	req.AddCookie(&http.Cookie{Name: "localai", Value: s.token})
	req.Header.Set("Origin", "http://"+s.addr)
	req.Header.Set("X-LocalAI", "1")
	w = httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	var parsed Model
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &parsed) != nil || parsed.ID != variant.ID || parsed.Status != "download" || parsed.Installed {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestHFConcurrentCatalog(t *testing.T) {
	s := Studio{data: t.TempDir()}
	s.hf.api = mockHFRepo(t, "false")
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = s.catalog()
				_ = s.allModels()
			}
		}()
	}
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.importHF(context.Background(), hfTestRepo, hfTestRevision, "quant/Mini.Q4_K_M.gguf"); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if len(s.allModels()) != 1 {
		t.Fatal("duplicate pins")
	}
}
func TestHFPublicMetadataLive(t *testing.T) {
	if os.Getenv("LOCALAI_TEST_HF_LIVE") != "1" {
		t.Skip("explicit network smoke only")
	}
	a := publicHFAPI()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	page, e := a.search(ctx, "Qwen", "gguf", "")
	if e != nil || len(page.Models) == 0 {
		t.Fatal(page, e)
	}
	repo, e := a.repo(ctx, "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF", "")
	if e != nil || len(repo.Files) == 0 {
		t.Fatal(repo, e)
	}
	pinned, e := a.repo(ctx, repo.ID, repo.Revision)
	if e != nil || pinned.Revision != repo.Revision {
		t.Fatal(pinned, e)
	}
	compatible := 0
	for _, f := range pinned.Files {
		if f.Compatible {
			compatible++
		}
	}
	if compatible == 0 {
		t.Fatal("no downloadable GGUF variants")
	}
	t.Logf("HF: search=%d, pagination=%v, pinned repo=%s, compatible files=%d", len(page.Models), page.NextCursor != "", repo.ID, compatible)
}

func TestHFArchiveDownloadOnly(t *testing.T) {
	s := Studio{data: t.TempDir(), downloads: map[string]int64{}, downloadErr: map[string]string{}, deps: map[string]bool{"torch": true, "diffusers": true, "PIL": true, "transformers": true, "safetensors": true, "accelerate": true}}
	s.hf.api = mockHFRepo(t, "false")
	repo, e := s.hfAPI().repo(context.Background(), hfTestRepo, "")
	if e != nil {
		t.Fatal(e)
	}
	downloadable := 0
	for _, f := range repo.Files {
		if f.Downloadable {
			downloadable++
		}
		if f.Compatible && !f.Downloadable {
			t.Fatalf("compatible without download: %+v", f)
		}
	}
	if downloadable != 7 {
		t.Fatalf("downloads=%d", downloadable)
	}
	for _, file := range []string{"model.safetensors", "Mini.Q6_K-00001-of-00002.gguf", "mmproj-F16.gguf"} {
		if _, e = s.importHF(context.Background(), hfTestRepo, hfTestRevision, file); e == nil {
			t.Fatal("unsupported file executable", file)
		}
		m, e := s.importHF(context.Background(), hfTestRepo, hfTestRevision, file, true)
		if e != nil || m.Kind != "archive" || !strings.HasPrefix(m.ID, "hf-archive-") || len(m.Caps) > 0 || m.RAM != 0 || m.HFFile != file || !strings.HasSuffix(m.StorageFile, filepath.Ext(file)) {
			t.Fatal(m, e)
		}
		a := m.files[0]
		if e = os.WriteFile(a.partial(), hfTestData, 0600); e != nil {
			t.Fatal(e)
		}
		if e = s.transfer(context.Background(), a, func(int64) {}); e != nil {
			t.Fatal(e)
		}
		found := false
		for _, item := range s.catalog() {
			if item.ID == m.ID {
				found = true
				if !item.Installed || item.Status != "stored" {
					t.Fatal(item)
				}
			}
		}
		if !found {
			t.Fatal("archive missing")
		}
		w := httptest.NewRecorder()
		s.chat(w, httptest.NewRequest("POST", "/api/chat", strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"test"}]}`, m.ID))))
		if w.Code != 400 {
			t.Fatalf("chat accepted archive: %d", w.Code)
		}
	}
	if _, e = s.importHF(context.Background(), hfTestRepo, hfTestRevision, "NoHash.Q4.gguf", true); e == nil {
		t.Fatal("unverified archive accepted")
	}
	if _, e = s.importHF(context.Background(), hfTestRepo, hfTestRevision, "../attack.gguf", true); e == nil {
		t.Fatal("unsafe archive accepted")
	}
	s.hf.api = mockHFRepo(t, `"manual"`)
	if _, e = s.importHF(context.Background(), hfTestRepo, hfTestRevision, "model.safetensors", true); e == nil {
		t.Fatal("gated archive accepted")
	}
	// Verify archive/catalog persistence does not accidentally register chat.
	s2 := Studio{data: s.data}
	s2.loadHFModels()
	for _, m := range s2.catalog() {
		if m.Kind != "archive" || m.Status != "stored" {
			t.Fatal(m)
		}
	}
}
