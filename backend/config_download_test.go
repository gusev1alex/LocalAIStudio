package main

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPinnedConfigNetworkOptIn(t *testing.T) {
	if os.Getenv("STUDIO_TEST_METADATA") != "1" {
		t.Skip("offline by default")
	}
	dir := t.TempDir()
	s := Studio{data: dir, models: []Model{{ID: "sd15", Kind: "photo"}}}
	s.setupPacks(dir)
	for _, a := range s.models[0].files {
		if a.Name != "model_index.json" || a.Size > 1024 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if e := s.transfer(ctx, a, func(int64) {}); e != nil {
			t.Fatal(e)
		}
		if e := checkFile(ctx, a.path, a); e != nil {
			t.Fatal(e)
		}
		t.Log(a.Name, a.Size, "bytes verified")
		return
	}
	t.Fatal("missing config")
}
