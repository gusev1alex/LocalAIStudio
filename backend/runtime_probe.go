package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func probeLocal(program string, args ...string) string {
	if program == "" || strings.Contains(strings.ToLower(program), "windowsapps") {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	b, e := cmd.CombinedOutput()
	if e != nil {
		return ""
	}
	return string(b)
}
func detectLocal(py, llama string) map[string]string {
	found := map[string]string{}
	if strings.Contains(probeLocal(py, "-I", "-S", "-c", "import sys; assert sys.version_info>=(3,10);print('studio-ok')"), "studio-ok") {
		found["python"] = "ok"
	}
	out := probeLocal(llama, "--list-devices")
	if strings.Contains(out, "Available devices:") {
		found["cpu"] = "none"
	}
	re := regexp.MustCompile("(?im)^\\s*((?:CUDA|Vulkan|MTL|ROCm|HIP)[0-9]+):[^\\n]*?([0-9]+) MiB free")
	for _, m := range re.FindAllStringSubmatch(out, -1) {
		v, _ := strconv.Atoi(m[2])
		if v < 1024 {
			continue
		}
		key := strings.ToLower(strings.TrimRight(m[1], "0123456789"))
		if key == "mtl" {
			key = "metal"
		}
		if key == "hip" {
			key = "rocm"
		}
		if found[key] == "" {
			found[key] = m[1]
			found[key+"_free"] = m[2]
		}
	}
	return found
}
func (s *Studio) chatDevice(m Model) (string, string) {
	var cfg struct{ Backend string }
	b, _ := os.ReadFile(filepath.Join(s.data, "onboarding.json"))
	json.Unmarshal(b, &cfg)
	if override := os.Getenv("LOCALAI_DEVICE"); override != "" {
		cfg.Backend = strings.ToLower(override)
	}
	st, e := os.Stat(m.Path)
	if e != nil {
		return "none", "0"
	}
	devices := s.devices
	if runtime.GOOS == "windows" {
		devices = detectLocal(s.python, s.llama)
	}
	for _, k := range []string{"metal", "cuda", "rocm", "vulkan"} {
		if cfg.Backend != "" && cfg.Backend != "auto" && cfg.Backend != k {
			continue
		}
		if name := devices[k]; name != "" {
			free, _ := strconv.Atoi(devices[k+"_free"])
			if int64(free) >= st.Size()/(1<<20)+1536 {
				return name, "99"
			}
		}
	}
	return "none", "0"
}
