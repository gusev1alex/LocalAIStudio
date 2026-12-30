package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransferSafety(t *testing.T) {
	for _, mode := range []string{"resume", "ignored", "wrong-range", "digest", "existing", "cancel", "truncated", "full-part"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			s := Studio{data: root}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const data = "GGUFdemo"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") != "bytes=4-" {
					t.Error("wrong resume")
				}
				switch mode {
				case "ignored":
					fmt.Fprint(w, data)
					return
				case "full-part", "existing":
					t.Error("unexpected network")
					return
				}
				span := "bytes 4-7/8"
				if mode == "wrong-range" {
					span = "bytes 4-7/80"
				}
				w.Header().Set("Content-Range", span)
				w.WriteHeader(206)
				if mode == "truncated" {
					fmt.Fprint(w, "de")
					return
				}
				if mode == "digest" {
					fmt.Fprint(w, "oops")
					return
				}
				fmt.Fprint(w, "demo")
			}))
			defer srv.Close()
			a := asset{path: filepath.Join(root, "demo"), URL: srv.URL, Size: 8, SHA: fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}
			piece := "GGUF"
			if mode == "full-part" {
				piece = data
			}
			if err := os.WriteFile(a.partial(), []byte(piece), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "existing" {
				os.WriteFile(a.path, []byte("original"), 0600)
			}
			e := s.transfer(ctx, a, func(n int64) {
				if mode == "cancel" {
					cancel()
				}
			})
			b, _ := os.ReadFile(a.path)
			switch mode {
			case "resume", "ignored", "full-part":
				if e != nil || string(b) != data {
					t.Fatal(e, string(b))
				}
			case "existing":
				if e == nil || string(b) != "original" {
					t.Fatal("overwritten")
				}
			default:
				if e == nil || b != nil {
					t.Fatal("bad transfer installed")
				}
				if mode == "cancel" && fileSize(a.partial()) != 4 {
					t.Fatal("lost partial")
				}
				if mode == "digest" && fileSize(a.partial()) != 0 {
					t.Fatal("bad data retained")
				}
			}
		})
	}
}
func TestCatalogPins(t *testing.T) {
	dir := t.TempDir()
	s := Studio{models: []Model{{ID: "sd15", Kind: "photo"}, {ID: "motion", Kind: "video"}, {ID: "qwen08", Kind: "chat", Path: filepath.Join(dir, "test.gguf")}}}
	s.setupPacks(dir)
	for i, size := range []int64{2742217630, 3649919878, 541903360} {
		m := s.models[i]
		if m.Size != size {
			t.Fatal(m.Size)
		}
		for _, a := range m.files {
			if len(a.SHA) != 64 || !strings.HasPrefix(a.URL, "https://huggingface.co/") || strings.Contains(a.URL, "/main/") {
				t.Fatal(a.Name)
			}
		}
	}
	if s.models[1].files[0].path != s.models[0].files[0].path {
		t.Fatal("duplicate weights")
	}
}
func TestOffloadBusy(t *testing.T) {
	s := Studio{gate: make(chan struct{}, 1), policy: Policy{IdleMinutes: 1}, lastUsed: time.Now(), active: &Runtime{Done: make(chan struct{})}}
	s.gate <- struct{}{}
	s.offload(time.Now().Add(time.Hour))
	s.unlock()
	s.offload(time.Now())
	if s.active == nil {
		t.Fatal("early offload")
	}
}
func TestArchiveCollision(t *testing.T) {
	d, e := openStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer d.close()
	a := StoredChat{ID: "first", Messages: []StoredMessage{{ID: "duplicate", Role: "user", Content: "Original"}}}
	if e = d.save(a, true); e != nil {
		t.Fatal(e)
	}
	a.ID = "second"
	a.Messages[0].Content = "replacement"
	a.Messages[0].Annotation = ""
	if d.save(a, true) == nil {
		t.Fatal("cross-chat collision")
	}
	hits, _, e := d.recall("Original", "", 700)
	if e != nil || len(hits) != 1 || hits[0].ID != "first" {
		t.Fatal("original lost")
	}
}
