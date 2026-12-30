package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSQLiteMigrationSearchAndSelection(t *testing.T) {
	dir := t.TempDir()
	old := []StoredChat{{ID: "old", Title: "Archive", Model: "qwen2", Updated: time.Now().Unix() - 7200, Messages: []StoredMessage{{Role: "user", Content: "Поиск по уникальной фразе " + strings.Repeat("x", 180) + " секретный-хвост"}, {Role: "assistant", Content: "ответ"}}}}
	b, _ := json.Marshal(old)
	p := filepath.Join(dir, "history.json")
	_ = os.WriteFile(p, b, 0600)
	d, e := openStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer d.close()
	rows, e := d.list("уникальной")
	if e != nil || len(rows) != 1 {
		t.Fatalf("fts: %v %v", rows, e)
	}
	rows, e = d.list("хвост")
	if e != nil || len(rows) != 0 {
		t.Fatal("full text unexpectedly indexed")
	}
	if e = d.resetIdle(1); e != nil {
		t.Fatal(e)
	}
	c, e := d.detail("old")
	if e != nil {
		t.Fatal(e)
	}
	ms := c["messages"].([]map[string]any)
	if ms[0]["active"] != false || ms[0]["content"] != old[0].Messages[0].Content {
		t.Fatal("idle or payload lost")
	}
	if _, e = os.Stat(p); e != nil {
		t.Fatal("original lost")
	}
	d2, e := openStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer d2.close()
	c, e = d2.detail("old")
	if e != nil || len(c["messages"].([]map[string]any)) != 2 {
		t.Fatal("migration duplicated data")
	}
}
func TestTrimOldest(t *testing.T) {
	ms := []Message{{"user", strings.Repeat("z", 1200)}, {"assistant", strings.Repeat("y", 650)}, {"user", "new"}}
	out, n, e := trimContext(ms, 1024, 512)
	if e != nil || n != 2 || len(out) != 1 || out[0].Content != "new" {
		t.Fatalf("trim: %v %d %v", out, n, e)
	}
	if _, _, e = trimContext([]Message{{"user", strings.Repeat("x", 4000)}}, 1024, 512); e == nil {
		t.Fatal("oversized final prompt permitted")
	}
}
func TestPolicyBounds(t *testing.T) {
	p := defaults()
	if e := validPolicy(p); e != nil {
		t.Fatal(e)
	}
	p.TotalMiB = 1
	if validPolicy(p) == nil {
		t.Fatal("invalid RAM limit allowed")
	}
}
