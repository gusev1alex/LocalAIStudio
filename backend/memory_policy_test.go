package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedMemoryPolicyMigration(t *testing.T) {
	s := Studio{data: t.TempDir()}
	legacy := `{"total_mib":6144,"reserve_mib":4096,"idle_minutes":13,"idle_hours":6,"models":{"qwen2":{"limit_mib":1024,"context":3072,"mapping":false},"qwen4":{"limit_mib":2048,"context":8192,"mapping":true}}}`
	if err := os.WriteFile(filepath.Join(s.data, "policy.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	s.loadPolicy()
	p := s.getPolicy()
	if p.TotalMiB != 6144 || p.SwapEnabled || p.IdleMinutes != 13 || p.IdleHours != 6 || s.modelPolicy(Model{ID: "qwen2"}).Context != 3072 || s.modelPolicy(Model{ID: "qwen4"}).Context != 8192 || s.modelPolicy(Model{ID: "sd"}).Context != 4096 {
		t.Fatalf("migration %+v", p)
	}
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "reserve_mib") || strings.Contains(string(b), "limit_mib") || strings.Contains(string(b), "mapping") {
		t.Fatal(string(b))
	}
	p.SwapEnabled = true
	p.SwapMiB = 2048
	if err := s.setPolicy(p); err != nil {
		t.Fatal(err)
	}
	s.loadPolicy()
	if q := s.getPolicy(); q.capacity() != 8192 || q.TotalMiB != 6144 || !q.SwapEnabled {
		t.Fatalf("roundtrip %+v", q)
	}
	p.SwapEnabled = false
	if p.capacity() != 6144 {
		t.Fatal("disabled swap grants capacity")
	}
}
func TestMemoryViolationShared(t *testing.T) {
	p := Policy{TotalMiB: 4096, SwapMiB: 2048}
	if memoryViolation(p, 4096, 0) != "" || memoryViolation(p, 4097, 0) == "" || memoryViolation(p, 2048, 1) == "" {
		t.Fatal("RAM/no swap")
	}
	p.SwapEnabled = true
	if memoryViolation(p, 4096, 2048) != "" || memoryViolation(p, 4096, 2049) == "" || memoryViolation(p, 4097, 0) == "" || memoryViolation(p, 512, -1) == "" {
		t.Fatal("separate soft RAM and swap guards")
	}
	p.SwapMiB = 0
	p.IdleMinutes = 10
	p.IdleHours = 4
	if validPolicy(p) == nil {
		t.Fatal("zero enabled swap accepted")
	}
}
