package main

import (
	"strings"
	"testing"
	"time"
)

func TestRecallIntentRU(t *testing.T) {
	for _, x := range []string{"Найди, мы с тобой недавно говорили про фотограмметрию", "Вспомни наш разговор о фотограмметрии", "найди в истории: фотограмметрия", "Поищи в истории фотограмметрию"} {
		q, ok := recallIntent(x)
		if !ok || !strings.Contains(q, "фотограмметр") {
			t.Fatalf("intent not found: %q %q %v", x, q, ok)
		}
	}
	if _, ok := recallIntent("Объясни, как работает фотограмметрия"); ok {
		t.Fatal("requires explicit request")
	}
}
func TestRecallBoundedArchiveAndExclusion(t *testing.T) {
	d, e := openStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer d.close()
	no := false
	old := StoredChat{ID: "archive", Title: "Проект фото", Model: "qwen2", Updated: time.Now().Unix() - 86400, Messages: []StoredMessage{
		{Role: "user", Content: "Фотограмметрия для макбука", Active: &no},
		{Role: "assistant", Content: "Тестовый код проекта: АЛЬФА-728. " + strings.Repeat("x", 700), Active: &no},
		{Role: "assistant", Content: "НЕ ПОКАЗЫВАТЬ СКРЫТЫЙ МАРКЕР", Active: &no, Excluded: true},
	}}
	if e = d.save(old, true); e != nil {
		t.Fatal(e)
	}
	current := StoredChat{ID: "current", Title: "Сам запрос", Model: "qwen2", Messages: []StoredMessage{{Role: "user", Content: "Найди в истории: фотограмметрия"}}}
	if e = d.save(current, true); e != nil {
		t.Fatal(e)
	}
	sources, excerpt, e := d.recall("фотограмметрии", "current", 700)
	if e != nil || len(sources) != 1 || sources[0].ID != "archive" || sources[0].Messages != 3 || !sources[0].Included {
		t.Fatalf("recall error: %+v %s %v", sources, excerpt, e)
	}
	if !strings.Contains(excerpt, "АЛЬФА-728") || strings.Contains(excerpt, "СКРЫТЫЙ") || tokenEstimate([]Message{{"user", excerpt}}) > 700 {
		t.Fatalf("invalid evidence: %q", excerpt)
	}
	src, short, e := d.recall("фотограмметрии", "current", 25)
	if e != nil || len(src) != 1 || src[0].Included || short != "" {
		t.Fatal("budget guard failed")
	}
	src, _, e = d.recall("СКРЫТЫЙ МАРКЕР", "current", 700)
	if e != nil || len(src) != 0 {
		t.Fatal("excluded message matched")
	}
	src, _, e = d.recall("фотограмметрии", "archive", 700)
	if e != nil || len(src) != 1 || src[0].ID != "current" {
		t.Fatal("current exclusion failed")
	}
}
func TestRecommendationUsesMeasurements(t *testing.T) {
	m := Model{ID: "qwen2", Kind: "chat", Size: 1396198496}
	mp := ModelPolicy{4096, 4096, true}
	p := Policy{TotalMiB: 10240, ReserveMiB: 3072}
	r0 := recommend(m, mp, p, UsageStat{}, 16384, 60)
	u := UsageStat{Requests: 4, MeasuredMiB: 5000, AvgPrompt: 3100, AvgCompletion: 300, MaxPrompt: 3500, MaxCompletion: 500, AvgMessageTokens: 120, TokenSamples: 4}
	r := recommend(m, mp, p, u, 16384, 60)
	if r.RecommendedMiB <= r0.RecommendedMiB || r.RecommendedContext <= r0.RecommendedContext || r.EstimatedMessages == 0 || r.MeasuredMiB != 5000 || !r.Feasible {
		t.Fatalf("recommendation didn't react: %+v %+v", r0, r)
	}
	p.TotalMiB = 2048
	r = recommend(m, mp, p, u, 16384, 60)
	if r.Feasible {
		t.Fatal("unsafe recommendation")
	}
}
func TestUsageAggregate(t *testing.T) {
	d, e := openStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer d.close()
	_, e = d.query("INSERT INTO telemetry VALUES(?,?,?,?,?,?,?,?,?,?)", 1, "qwen2", 120, 60, 30, 100, 1500, 2700, 0, 2)
	if e != nil {
		t.Fatal(e)
	}
	u, e := d.usageStats()
	if e != nil || u["qwen2"].AvgMessageTokens != 60 || u["qwen2"].MeasuredMiB != 1500 {
		t.Fatalf("aggregation failed: %+v %v", u, e)
	}
}
