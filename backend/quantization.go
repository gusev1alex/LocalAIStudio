package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type QuantOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	WeightMiB   int    `json:"weight_mib"`
	EstimateMiB int    `json:"estimate_mib"`
	Ready       bool   `json:"ready"`
}
type ggufQuant struct {
	name string
	bits float64
}

// general.file_type values are llama_ftype, not tensor-type enum values.
var quantTypes = map[uint32]ggufQuant{
	0: {"F32", 32}, 1: {"F16", 16}, 2: {"Q4_0", 4.8}, 3: {"Q4_1", 5.2},
	7: {"Q8_0", 8.5}, 8: {"Q5_0", 5.7}, 9: {"Q5_1", 6.1},
	10: {"Q2_K", 3.1}, 11: {"Q3_K_S", 3.7}, 12: {"Q3_K_M", 4.1},
	13: {"Q3_K_L", 4.4}, 14: {"Q4_K_S", 4.8}, 15: {"Q4_K_M", 5.1},
	16: {"Q5_K_S", 5.7}, 17: {"Q5_K_M", 5.9}, 18: {"Q6_K", 6.8},
	19: {"IQ2_XXS", 2.0625}, 20: {"IQ2_XS", 2.3125}, 21: {"Q2_K_S", 2.9},
	22: {"IQ3_XS", 3.3}, 23: {"IQ3_XXS", 3.0625}, 24: {"IQ1_S", 1.5625},
	25: {"IQ4_NL", 4.5}, 26: {"IQ3_S", 3.4375}, 27: {"IQ3_M", 3.66},
	28: {"IQ2_S", 2.5}, 29: {"IQ2_M", 2.7}, 30: {"IQ4_XS", 4.25},
	31: {"IQ1_M", 1.75}, 32: {"BF16", 16}, 36: {"TQ1_0", 1.69},
	37: {"TQ2_0", 2.06}, 38: {"MXFP4_MOE", 4.25}, 39: {"NVFP4", 4.5},
	40: {"Q1_0", 1.125}, 41: {"Q2_0", 2.25}, 42: {"F8_E4M3", 8},
	143: {"PTQ1_0", 1.75},
}

// Only formats feasible without a separate importance-matrix calibration.
// Other imported quantizations may be loaded as-is, not synthesized here.
var quantTargets = []ggufQuant{
	{"Q8_0", 8.5}, {"Q6_K", 6.8}, {"Q5_K_M", 5.9}, {"Q5_K_S", 5.7},
	{"Q5_0", 5.7}, {"Q4_K_M", 5.1}, {"Q4_K_S", 4.8}, {"Q4_0", 4.8},
	{"Q3_K_L", 4.4}, {"Q3_K_M", 4.1}, {"Q3_K_S", 3.7},
	{"Q2_K", 3.1}, {"Q2_K_S", 2.9},
}

// GGUF v2/v3 metadata only, bounded reads of keys; skip tensor data.
func ggufType(path string) (ggufQuant, error) {
	f, e := os.Open(path)
	if e != nil {
		return ggufQuant{}, e
	}
	defer f.Close()
	read32 := func() (n uint32, e error) { e = binary.Read(f, binary.LittleEndian, &n); return }
	read64 := func() (n uint64, e error) { e = binary.Read(f, binary.LittleEndian, &n); return }
	var magic [4]byte
	if _, e = io.ReadFull(f, magic[:]); e != nil || string(magic[:]) != "GGUF" {
		return ggufQuant{}, fmt.Errorf("invalid GGUF")
	}
	version, e := read32()
	if e != nil || (version != 2 && version != 3) {
		return ggufQuant{}, fmt.Errorf("unsupported GGUF version")
	}
	if _, e = read64(); e != nil {
		return ggufQuant{}, e
	}
	count, e := read64()
	if e != nil || count > 100000 {
		return ggufQuant{}, fmt.Errorf("invalid KV count")
	}
	sizes := map[uint32]uint64{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}
	var skip func(uint32, int) error
	skip = func(t uint32, depth int) error {
		if depth > 2 {
			return fmt.Errorf("nested GGUF array")
		}
		if t == 8 {
			n, e := read64()
			if e != nil || n > 1<<30 {
				return fmt.Errorf("invalid string")
			}
			_, e = f.Seek(int64(n), io.SeekCurrent)
			return e
		}
		if t == 9 {
			t, e := read32()
			if e != nil {
				return e
			}
			n, e := read64()
			if e != nil || n > 10000000 {
				return fmt.Errorf("invalid array")
			}
			if z, ok := sizes[t]; ok {
				_, e = f.Seek(int64(z*n), io.SeekCurrent)
				return e
			}
			for i := uint64(0); i < n; i++ {
				if e = skip(t, depth+1); e != nil {
					return e
				}
			}
			return nil
		}
		z, ok := sizes[t]
		if !ok {
			return fmt.Errorf("unknown GGUF type")
		}
		_, e := f.Seek(int64(z), io.SeekCurrent)
		return e
	}
	for i := uint64(0); i < count; i++ {
		n, e := read64()
		if e != nil || n > 4096 {
			return ggufQuant{}, fmt.Errorf("invalid key")
		}
		k := make([]byte, n)
		if _, e = io.ReadFull(f, k); e != nil {
			return ggufQuant{}, e
		}
		t, e := read32()
		if e != nil {
			return ggufQuant{}, e
		}
		if string(k) == "general.file_type" && t == 4 {
			v, e := read32()
			q, ok := quantTypes[v]
			if e != nil || !ok {
				return ggufQuant{}, fmt.Errorf("unsupported file type %d", v)
			}
			return q, nil
		}
		if e = skip(t, 0); e != nil {
			return ggufQuant{}, e
		}
	}
	return ggufQuant{}, fmt.Errorf("GGUF has no file type")
}
func (s *Studio) quantizer() string {
	n := "llama-quantize"
	if runtime.GOOS == "windows" {
		n += ".exe"
	}
	return firstExecutable(filepath.Join(filepath.Dir(s.llama), n), lookPath(n))
}
func variantPath(data string, m Model, target string) string {
	st, e := os.Stat(m.Path)
	if e != nil {
		return ""
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", m.Path, st.Size(), st.ModTime().UnixNano())))
	return filepath.Join(data, "quantized", m.ID, fmt.Sprintf("%x-%s.gguf", key[:8], target))
}
func allowedQuant(m Model, target string) (ggufQuant, ggufQuant, error) {
	if m.Kind != "chat" || m.ID == "qwen7vl" {
		return ggufQuant{}, ggufQuant{}, fmt.Errorf("Для этой модели доступен только исходный формат")
	}
	from, e := ggufType(m.Path)
	if e != nil {
		return from, ggufQuant{}, e
	}
	for _, to := range quantTargets {
		if to.name == target && to.bits < from.bits {
			return from, to, nil
		}
	}
	return from, ggufQuant{}, fmt.Errorf("Нельзя восстановить точность из уже квантованных весов. Выберите меньшую разрядность или исходник.")
}
func voxBits(choice string) int {
	switch choice {
	case "MLX-4":
		return 4
	case "MLX-6":
		return 6
	case "MLX-8":
		return 8
	case "MLX-BF16":
		return 0
	}
	if physicalMiB() <= 16384 {
		return 6
	}
	return 0
}
func voxEstimate(bits int) int {
	switch bits {
	case 4:
		return 4096
	case 6:
		return 4352
	case 8:
		return 4864
	default:
		return 6500
	}
}
func (s *Studio) quantOptions(m Model, ctx int) []QuantOption {
	w, _, t := estimates(m, ctx)
	if m.ID == "vox" && runtime.GOOS == "darwin" {
		return []QuantOption{{"original", "Авто · по RAM", w, voxEstimate(voxBits("")), true}, {"MLX-4", "MLX · 4 бит (LM)", w, voxEstimate(4), true}, {"MLX-6", "MLX · 6 бит (LM)", w, voxEstimate(6), true}, {"MLX-8", "MLX · 8 бит (LM)", w, voxEstimate(8), true}, {"MLX-BF16", "Исходные BF16", w, voxEstimate(0), true}}
	}
	name := "Исходные веса"
	if q, e := ggufType(m.Path); e == nil {
		name = q.name + " · исходник"
	}
	options := []QuantOption{{"original", name, w, t, modelFile(m.Path)}}
	if m.Kind != "chat" || m.ID == "qwen7vl" {
		return options
	}
	from, e := ggufType(m.Path)
	if e != nil {
		return options
	}
	canConvert := s.quantizer() != ""
	for _, to := range quantTargets {
		if to.bits >= from.bits {
			continue
		}
		target := variantPath(s.data, m, to.name)
		// Mixed GGUF tensor layouts vary; this is a live approximate estimate.
		weight := int(float64(w) * to.bits / from.bits * 1.03)
		ok := false
		if st, e := os.Stat(target); e == nil && modelFile(target) {
			if q, e := ggufType(target); e == nil && q.name == to.name {
				weight = int((st.Size() + 1048575) >> 20)
				ok = true
			}
		}
		if ok || canConvert {
			options = append(options, QuantOption{to.name, to.name, weight, weight + t - w, ok})
		}
	}
	return options
}
func (s *Studio) effectiveModel(m Model, mp ModelPolicy) (Model, error) {
	if m.ID == "vox" && runtime.GOOS == "darwin" && strings.HasPrefix(mp.Quantization, "MLX-") {
		return m, nil
	}
	if mp.Quantization == "" || mp.Quantization == "original" {
		return m, nil
	}
	if _, _, e := allowedQuant(m, mp.Quantization); e != nil {
		return m, e
	}
	target := variantPath(s.data, m, mp.Quantization)
	q, e := ggufType(target)
	if e != nil || q.name != mp.Quantization {
		return m, fmt.Errorf("Сначала подготовьте квантованные веса %s", mp.Quantization)
	}
	st, e := os.Stat(target)
	if e != nil {
		return m, e
	}
	m.Path = target
	m.Size = st.Size()
	m.files = nil
	return m, nil
}
func (s *Studio) handleQuantize(w http.ResponseWriter, r *http.Request) {
	var q struct{ Model, Target string }
	if r.Method != "POST" || decode(r, 4096, &q) != nil {
		fail(w, 400, "Некорректный запрос")
		return
	}
	m, e := s.find(q.Model)
	if e != nil {
		fail(w, 404, e.Error())
		return
	}
	if !s.lock(w) {
		return
	}
	defer s.unlock()
	if q.Target == "original" {
		s.stop()
		p := s.getPolicy()
		p.Models = copyModels(p.Models)
		mp := s.modelPolicy(m)
		mp.Quantization = ""
		p.Models[m.ID] = mp
		if e = s.setPolicy(p); e != nil {
			fail(w, 400, e.Error())
			return
		}
		writeJSON(w, 200, p)
		return
	}
	if m.ID == "vox" && runtime.GOOS == "darwin" && (q.Target == "MLX-4" || q.Target == "MLX-6" || q.Target == "MLX-8" || q.Target == "MLX-BF16") {
		s.stop()
		p := s.getPolicy()
		p.Models = copyModels(p.Models)
		mp := s.modelPolicy(m)
		mp.Quantization = q.Target
		p.Models[m.ID] = mp
		if e = s.setPolicy(p); e != nil {
			fail(w, 400, e.Error())
			return
		}
		writeJSON(w, 200, p)
		return
	}

	from, to, e := allowedQuant(m, q.Target)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	if e = s.checkPack(r.Context(), m); e != nil {
		fail(w, 409, e.Error())
		return
	}
	s.stop()
	target := variantPath(s.data, m, to.name)
	cached, cacheErr := ggufType(target)
	if cacheErr != nil || cached.name != to.name {
		exe := s.quantizer()
		if exe == "" {
			fail(w, 409, "Установите llama-quantize рядом с llama-server или скачайте готовый формат с Hugging Face")
			return
		}
		// Never overwrite an unexpected file or silently apply a broken cache.
		if _, statErr := os.Lstat(target); statErr == nil {
			fail(w, 409, "Обнаружена некорректная кэшированная копия. Исходные веса сохранены; выберите другой формат или удалите повреждённую копию вручную.")
			return
		}
		st, e := os.Stat(m.Path)
		if e != nil {
			fail(w, 409, "Исходные веса отсутствуют")
			return
		}
		if disk(s.data) < uint64(float64(st.Size())*to.bits/from.bits*1.2) {
			fail(w, 507, "Недостаточно места для новой копии")
			return
		}
		if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			fail(w, 500, e.Error())
			return
		}
		output := target + "." + secret() + ".tmp"
		defer os.Remove(output)
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
		defer cancel()
		args := []string{"--max-buffer-size", "256"}
		if from.bits < 16 {
			args = append(args, "--allow-requantize")
		}
		args = append(args, m.Path, output, to.name)
		cmd := exec.CommandContext(ctx, exe, args...)
		log, e := os.CreateTemp(s.data, "quantize-*.log")
		if e != nil {
			fail(w, 500, e.Error())
			return
		}
		defer log.Close()
		cmd.Stdout = log
		cmd.Stderr = log
		s.beginMemoryEpoch()
		if e = cmd.Start(); e != nil {
			fail(w, 500, e.Error())
			return
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		tick := time.NewTicker(400 * time.Millisecond)
		defer tick.Stop()
		reason := ""
	loop:
		for {
			select {
			case e = <-done:
				break loop
			case <-tick.C:
				if reason = s.memoryReason(s.getPolicy(), runtimeRSS(cmd.Process.Pid), true); reason != "" {
					cancel()
					e = <-done
					break loop
				}
			}
		}
		if e != nil {
			if reason == "" {
				reason = "Квантование не удалось. Исходные веса сохранены; см. локальный журнал quantize."
			}
			fail(w, 500, reason)
			return
		}
		if q, e := ggufType(output); e != nil || q.name != to.name {
			fail(w, 500, "Формат выходных весов не соответствует выбранному")
			return
		}
		if e = os.Rename(output, target); e != nil {
			fail(w, 500, e.Error())
			return
		}
	}
	p := s.getPolicy()
	p.Models = copyModels(p.Models)
	mp := s.modelPolicy(m)
	mp.Quantization = to.name
	p.Models[m.ID] = mp
	if _, e = s.effectiveModel(m, mp); e != nil {
		fail(w, 500, e.Error())
		return
	}
	if e = s.setPolicy(p); e != nil {
		fail(w, 500, e.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"policy": p, "quantization": to.name, "file": filepath.Base(target), "note": strings.TrimSpace("Готова отдельная копия; исходник не изменён")})
}
func copyModels(in map[string]ModelPolicy) map[string]ModelPolicy {
	out := map[string]ModelPolicy{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
