package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type ModelPolicy struct {
	LimitMiB int  `json:"limit_mib"`
	Context  int  `json:"context"`
	Mapping  bool `json:"mapping"`
}
type Policy struct {
	IdleMinutes int                    `json:"idle_minutes"`
	TotalMiB    int                    `json:"total_mib"`
	ReserveMiB  int                    `json:"reserve_mib"`
	IdleHours   int                    `json:"idle_hours"`
	Models      map[string]ModelPolicy `json:"models"`
}

func defaults() Policy {
	mem := physicalMiB()
	if mem < 4096 {
		mem = 16384
	}
	return Policy{TotalMiB: min(10240, mem-3072), ReserveMiB: 3072, IdleHours: 4, IdleMinutes: 10, Models: map[string]ModelPolicy{"qwen08": {3072, 4096, true}, "qwen2": {4096, 4096, true}, "qwen4": {6144, 4096, true}, "qwen7coder": {8192, 4096, true}, "qwen7vl": {9216, 4096, true}, "vox": {8192, 4096, true}, "sd": {8192, 4096, true}, "ltx": {8192, 4096, true}}}
}
func (s *Studio) loadPolicy() {
	s.policy = defaults()
	b, e := os.ReadFile(filepath.Join(s.data, "policy.json"))
	if e == nil {
		p := defaults()
		if json.Unmarshal(b, &p) == nil && validPolicy(p) == nil {
			s.policy = p
		}
	}
}
func validPolicy(p Policy) error {
	mem := physicalMiB()
	if mem < 4096 {
		mem = 16384
	}
	if p.ReserveMiB < 2048 || p.ReserveMiB >= mem || p.TotalMiB < 1024 || p.TotalMiB > mem-p.ReserveMiB || p.IdleHours < 1 || p.IdleHours > 168 || p.IdleMinutes < 1 || p.IdleMinutes > 240 {
		return fmt.Errorf("Оставьте минимум 2 ГиБ системе, задайте лимит не выше RAM минус резерв, контекст 1–168 ч, выгрузку 1–240 минут")
	}
	for _, m := range p.Models {
		if m.LimitMiB < 512 || m.LimitMiB > mem-2048 || m.Context < 1024 || m.Context > 8192 || m.Context%1024 != 0 {
			return fmt.Errorf("Лимит модели или контекст вне допустимого диапазона")
		}
	}
	return nil
}
func (s *Studio) getPolicy() Policy { s.policyMu.Lock(); defer s.policyMu.Unlock(); return s.policy }
func (s *Studio) modelPolicy(m Model) ModelPolicy {
	p := s.getPolicy()
	q, ok := p.Models[m.ID]
	if !ok {
		q = ModelPolicy{min(p.TotalMiB, m.RAM*1024), 4096, true}
	}
	return q
}
func (s *Studio) setPolicy(p Policy) error {
	if p.IdleMinutes == 0 {
		p.IdleMinutes = 10
	}
	if e := validPolicy(p); e != nil {
		return e
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	b, e := json.MarshalIndent(p, "", "  ")
	if e != nil {
		return e
	}
	tmp := filepath.Join(s.data, "policy.tmp")
	if e = os.WriteFile(tmp, b, 0600); e != nil {
		return e
	}
	if e = os.Rename(tmp, filepath.Join(s.data, "policy.json")); e != nil {
		return e
	}
	s.policy = p
	return nil
}
func estimates(m Model, context int) (weights, kv, total int) {
	if m.Kind != "chat" {
		if m.ID == "vox" {
			return int(m.Size >> 20), 0, 6500
		}
		return int(m.Size >> 20), 0, m.RAM * 1024
	}
	size := m.Size
	if size == 0 {
		if x, e := os.Stat(m.Path); e == nil {
			size = x.Size()
		}
	} else if len(m.files) <= 1 {
		if x, e := os.Stat(m.Path); e == nil {
			size = x.Size()
		}
	}
	weights = int(math.Ceil(float64(size) / 1048576))
	kv = int(math.Ceil(float64(context) * 0.125))
	total = weights + kv + 896
	return
}
func (s *Studio) budget(m Model, warmRSS float64) (ModelPolicy, int, int, error) {
	p := s.getPolicy()
	mp := s.modelPolicy(m)
	limit := min(p.TotalMiB, mp.LimitMiB)
	_, _, estimate := estimates(m, mp.Context)
	if estimate > limit {
		return mp, limit, estimate, fmt.Errorf("Оценка %d МиБ выше лимита %d МиБ. Снизьте контекст или выберите меньшую модель", estimate, limit)
	}
	free := sysFreePct()
	if free < 0 {
		return mp, limit, estimate, fmt.Errorf("Не удалось измерить доступность памяти")
	}
	available := physicalMiB()*free/100 - p.ReserveMiB + int(warmRSS)
	if available < estimate {
		return mp, limit, estimate, fmt.Errorf("Системный резерв: доступно ориентировочно %d МиБ после резерва, нужно %d МиБ", available, estimate)
	}
	return mp, limit, estimate, nil
}
func tokenEstimate(messages []Message) int {
	n := 12
	for _, m := range messages {
		n += 12 + int(math.Ceil(float64(len(m.Content))/2.0))
	}
	return n
}
func trimContext(ms []Message, context, out int) ([]Message, int, error) {
	// Conservative estimate is not a tokenizer. Preserve final user turn, trim oldest first.
	limit := context - out - 64
	if limit < 1 {
		return nil, 0, fmt.Errorf("Контекст слишком мал")
	}
	start := 0
	for tokenEstimate(ms[start:]) > limit && start < len(ms)-1 {
		start++
	}
	for start < len(ms)-1 && ms[start].Role == "assistant" {
		start++
	}
	if tokenEstimate(ms[start:]) > limit {
		return nil, 0, fmt.Errorf("Последнее сообщение не помещается. Сократите текст или увеличьте безопасный контекст")
	}
	return ms[start:], start, nil
}
func (s *Studio) resourceState() map[string]any {
	p := s.getPolicy()
	mem, free := physicalMiB(), sysFreePct()
	r := map[string]any{"policy": p, "physical_mib": mem, "system_free_pct": free}
	s.mu.Lock()
	active := s.active
	last := s.lastUsed
	s.mu.Unlock()
	if active != nil {
		r["rss_mib"] = runtimeRSS(active.PID)
		r["active"] = active.Model
		r["idle_seconds"] = int(time.Since(last).Seconds())
	}
	items := map[string]any{}
	s.storageMu.Lock()
	stats, _ := s.db.usageStats()
	s.storageMu.Unlock()
	for _, m := range s.models {
		mp := s.modelPolicy(m)
		w, k, t := estimates(m, mp.Context)
		_, _, floor := estimates(m, 1024)
		items[m.ID] = map[string]any{"weight_mib": w, "kv_est_mib": k, "estimated_mib": t, "limit_mib": min(p.TotalMiB, mp.LimitMiB), "minimum_mib": floor, "context": mp.Context, "mapping": mp.Mapping, "recommendation": recommend(m, mp, p, stats[m.ID], mem, 0)}
	}
	r["models"] = items
	return r
}
func parseInt(s string) int { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }
