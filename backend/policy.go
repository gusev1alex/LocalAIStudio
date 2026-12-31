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
	Context      int    `json:"context"`
	Quantization string `json:"quantization,omitempty"`
}
type Policy struct {
	IdleMinutes int                    `json:"idle_minutes"`
	TotalMiB    int                    `json:"total_mib"` // shared resident RAM budget
	SwapEnabled bool                   `json:"swap_enabled"`
	SwapMiB     int                    `json:"swap_mib"`
	IdleHours   int                    `json:"idle_hours"`
	Models      map[string]ModelPolicy `json:"models"`
}

func defaults() Policy {
	mem := physicalMiB()
	if mem < 1024 {
		mem = 16384
	}
	return Policy{TotalMiB: min(10240, mem), SwapMiB: 4096, IdleHours: 4, IdleMinutes: 10, Models: map[string]ModelPolicy{}}
}
func (p Policy) swapAllowance() int {
	if !p.SwapEnabled {
		return 0
	}
	return p.SwapMiB
}
func (p Policy) capacity() int { return p.TotalMiB + p.swapAllowance() }

// Track growth of system-wide swap since before any currently resident Studio
// runtime started. The OS controls paging; this is a conservative soft guard,
// not process-specific attribution or a system swap configuration change.
func (s *Studio) beginMemoryEpoch() {
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	if active == nil && s.speechPID() == 0 {
		s.memoryMu.Lock()
		s.swapBaseline = swapUsageMiB()
		s.swapObserved = true
		s.memoryMu.Unlock()
	}
}
func (s *Studio) swapGrowth() int {
	s.memoryMu.Lock()
	defer s.memoryMu.Unlock()
	if !s.swapObserved {
		return 0
	}
	current := swapUsageMiB()
	if current < 0 || s.swapBaseline < 0 {
		return -1
	}
	return max(0, current-s.swapBaseline)
}
func (s *Studio) availableMiB(p Policy) int {
	free := sysFreePct()
	if free < 0 {
		return -1
	}
	swap := 0
	if p.SwapEnabled {
		growth := s.swapGrowth()
		if growth < 0 {
			return -1
		}
		swap = min(max(0, p.swapAllowance()-growth), int(disk(s.data)>>20))
	}
	return physicalMiB()*free/100 + swap
}
func memoryViolation(p Policy, rss float64, growth int) string {
	if rss > float64(p.TotalMiB) {
		return "Достигнут общий лимит RAM"
	}
	if growth < 0 {
		return "Нет данных о swap; не удаётся контролировать общий лимит"
	}
	if growth > p.swapAllowance() {
		return "Достигнут общий лимит дополнительного swap"
	}
	return ""
}
func (s *Studio) memoryReason(p Policy, rss float64, checkSwap bool) string {
	growth := 0
	if checkSwap {
		growth = s.swapGrowth()
	}
	return memoryViolation(p, rss, growth)
}
func (s *Studio) residentRSS() float64 {
	s.mu.Lock()
	a := s.active
	s.mu.Unlock()
	total := runtimeRSS(s.speechPID())
	if a != nil {
		total += runtimeRSS(a.PID)
		if a.Cmd != nil && a.Cmd.Process != nil {
			total += runtimeRSS(a.Cmd.Process.Pid)
		}
	}
	return total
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
	if mem < 1024 {
		mem = 16384
	}
	if p.TotalMiB < 1024 || p.TotalMiB > mem || p.SwapMiB < 0 || p.SwapMiB > 1048576 || (p.SwapEnabled && p.SwapMiB == 0) || p.IdleHours < 1 || p.IdleHours > 168 || p.IdleMinutes < 1 || p.IdleMinutes > 240 {
		return fmt.Errorf("RAM: от 1024 МиБ до объёма устройства; swap: положительный лимит при включении; контекст 1–168 ч, выгрузка 1–240 минут")
	}
	for _, m := range p.Models {
		if m.Quantization != "" && m.Quantization != "original" {
			ok := m.Quantization == "MLX-4" || m.Quantization == "MLX-6" || m.Quantization == "MLX-8" || m.Quantization == "MLX-BF16"
			for _, q := range quantTargets {
				if q.name == m.Quantization {
					ok = true
				}
			}
			if !ok {
				return fmt.Errorf("Неизвестный формат квантования")
			}
		}
		if m.Context < 1024 || m.Context > 8192 || m.Context%1024 != 0 {
			return fmt.Errorf("Контекст вне допустимого диапазона")
		}
	}
	return nil
}
func (s *Studio) getPolicy() Policy { s.policyMu.Lock(); defer s.policyMu.Unlock(); return s.policy }
func (s *Studio) modelPolicy(m Model) ModelPolicy {
	p := s.getPolicy()
	q, ok := p.Models[m.ID]
	if !ok {
		q = ModelPolicy{Context: 4096}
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
	s.beginMemoryEpoch()
	limit := p.capacity()
	effective, e := s.effectiveModel(m, mp)
	if e != nil {
		return mp, limit, 0, e
	}
	_, _, estimate := estimates(effective, mp.Context)
	if m.ID == "vox" {
		estimate = voxEstimate(voxBits(mp.Quantization))
	}
	speech := int(runtimeRSS(s.speechPID()))
	if estimate+speech > limit {
		return mp, limit, estimate, fmt.Errorf("Оценка %d МиБ (вместе с голосом %d) выше общего бюджета %d МиБ. Снизьте контекст или выберите меньшую модель", estimate, estimate+speech, limit)
	}
	if reason := s.memoryReason(p, s.residentRSS(), true); reason != "" {
		return mp, limit, estimate, fmt.Errorf("%s", reason)
	}
	available := s.availableMiB(p) + int(warmRSS)
	if available < estimate {
		return mp, limit, estimate, fmt.Errorf("Сейчас доступно ориентировочно %d МиБ с учётом разрешённого swap, нужно %d МиБ", available, estimate)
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
	r := map[string]any{"policy": p, "physical_mib": mem, "system_free_pct": free, "swap_usage_mib": swapUsageMiB()}
	s.mu.Lock()
	active := s.active
	last := s.lastUsed
	s.mu.Unlock()
	if active != nil {
		r["rss_mib"] = s.residentRSS()
		r["active"] = active.Model
		r["idle_seconds"] = int(time.Since(last).Seconds())
	}
	items := map[string]any{}
	s.storageMu.Lock()
	stats, _ := s.db.usageStats()
	s.storageMu.Unlock()
	for _, m := range s.allModels() {
		if m.Kind == "archive" {
			continue
		}
		mp := s.modelPolicy(m)
		effective, e := s.effectiveModel(m, mp)
		if e != nil {
			effective = m
		}
		w, k, t := estimates(effective, mp.Context)
		_, _, floor := estimates(effective, 1024)
		if m.ID == "vox" {
			t = voxEstimate(voxBits(mp.Quantization))
			floor = voxEstimate(4)
		}
		items[m.ID] = map[string]any{"weight_mib": w, "kv_est_mib": k, "estimated_mib": t, "limit_mib": p.capacity(), "minimum_mib": floor, "context": mp.Context, "recommendation": recommend(effective, mp, p, stats[m.ID], mem, 0), "quantization": mp.Quantization, "quant_options": s.quantOptions(m, mp.Context)}
	}
	r["models"] = items
	r["swap_growth_mib"] = s.swapGrowth()
	r["available_mib"] = s.availableMiB(p)
	r["ram_limit_mib"] = p.TotalMiB
	return r
}
func parseInt(s string) int { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }
