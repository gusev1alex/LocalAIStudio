package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestAuthBoundary(t *testing.T) {
	s := Studio{addr: "127.0.0.1:12345", token: "test"}
	for _, c := range []struct {
		name, host, method, cookie, header, origin string
		ok                                         bool
	}{
		{"missing cookie", s.addr, "GET", "", "", "", false},
		{"wrong host", "example.com", "GET", "test", "", "", false},
		{"authenticated", s.addr, "GET", "test", "", "", true},
		{"cross-origin", s.addr, "POST", "test", "1", "https://example.com", false},
		{"missing header", s.addr, "POST", "test", "", "", false},
		{"local post", s.addr, "POST", "test", "1", "http://" + s.addr, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, "http://"+c.host+"/api/models", nil)
			if c.cookie != "" {
				r.AddCookie(&http.Cookie{Name: "localai", Value: c.cookie})
			}
			r.Header.Set("X-LocalAI", c.header)
			r.Header.Set("Origin", c.origin)
			if got := s.auth(httptest.NewRecorder(), r); got != c.ok {
				t.Fatalf("auth=%v want %v", got, c.ok)
			}
		})
	}
}
func TestCatalog(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "test.gguf")
	if e := os.WriteFile(p, []byte("GGUFdata"), 0600); e != nil {
		t.Fatal(e)
	}
	s := Studio{llama: p, models: []Model{{ID: "chat", Kind: "chat", Path: p}, {ID: "photo", Kind: "photo", Path: root}, {ID: "missing", Kind: "chat", Path: filepath.Join(root, "missing")}}, deps: map[string]bool{}}
	m := s.catalog()
	if m[0].Status != "ready" || m[1].Status != "dependency" || m[2].Status != "download" {
		t.Fatalf("unexpected catalog: %+v", m)
	}
	if _, e := s.find("../private"); e == nil {
		t.Fatal("unregistered model accepted")
	}
}
