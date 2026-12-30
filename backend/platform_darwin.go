//go:build darwin

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var percentage = regexp.MustCompile(`percentage:\s*([0-9]+)%`)

func sysctl(k string) string {
	b, _ := exec.Command("/usr/sbin/sysctl", "-n", k).Output()
	return strings.TrimSpace(string(b))
}
func chipName() string {
	chip := sysctl("machdep.cpu.brand_string")
	if chip == "" {
		return runtime.GOARCH
	}
	return chip
}
func acceleratorLabel(deps map[string]bool) string {
	if !deps["llama_metal"] {
		return "CPU · llama.cpp"
	}
	if deps["mlx_audio"] {
		return "Metal · llama.cpp / MLX"
	}
	return "Metal · llama.cpp"
}
func supportedBackends(deps map[string]bool) []map[string]any {
	return []map[string]any{
		{"id": "metal", "name": "Apple Metal (llama.cpp)", "available": true, "note": "Основной GPU-ускоритель для GGUF чата и агента"},
		{"id": "mlx", "name": "Apple MLX Audio", "available": deps["mlx_audio"], "note": "Доступен только на macOS Apple Silicon (VoxCPM2)"},
		{"id": "mps", "name": "PyTorch MPS", "available": deps["mps"], "note": "Фото и видео (Diffusers FP16 на Apple Silicon)"},
		{"id": "cpu", "name": "CPU Fallback", "available": true, "note": "Silero VAD / Silero RU TTS и резервный режим"},
	}
}
func disk(p string) uint64 {
	var b syscall.Statfs_t
	if syscall.Statfs(p, &b) != nil {
		return 0
	}
	return uint64(b.Bavail) * uint64(b.Bsize)
}
func physicalMiB() int {
	n, _ := strconv.ParseUint(sysctl("hw.memsize"), 10, 64)
	return int(n >> 20)
}
func sysFreePct() int {
	b, e := exec.Command("/usr/bin/memory_pressure", "-Q").Output()
	if e != nil {
		return -1
	}
	v := percentage.FindStringSubmatch(string(b))
	if len(v) < 2 {
		return -1
	}
	n, _ := strconv.Atoi(v[1])
	return n
}

var swapUsedPattern = regexp.MustCompile(`used\s*=\s*([0-9.]+)([KMG])`)

func parseSwapUsage(raw string) int {
	v := swapUsedPattern.FindStringSubmatch(raw)
	if len(v) != 3 {
		return -1
	}
	n, err := strconv.ParseFloat(v[1], 64)
	if err != nil {
		return -1
	}
	switch v[2] {
	case "K":
		n /= 1024
	case "G":
		n *= 1024
	}
	return int(n)
}
func swapUsageMiB() int { return parseSwapUsage(sysctl("vm.swapusage")) }
func runtimeRSS(pid int) float64 {
	if pid <= 0 {
		return 0
	}
	b, e := exec.Command("/bin/ps", "-p", strconv.Itoa(pid), "-o", "rss=").Output()
	if e != nil {
		return 0
	}
	n, _ := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	return n / 1024
}
func terminateProcess(cmd *exec.Cmd, done chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(7 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}
func openPartialFile(p string) (*os.File, func(), error) {
	f, e := os.OpenFile(p, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, nil, errors.New("Файл занят другой загрузкой")
	}
	return f, func() { _ = f.Close() }, nil
}
func validPartialStat(st os.FileInfo, maxSize int64) bool {
	if st == nil || !st.Mode().IsRegular() || st.Size() > maxSize {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	return !ok || sys.Nlink == 1
}
func defaultDataDir(home string) string {
	return filepath.Join(home, "Library", "Application Support", "Local AI Studio")
}
func defaultMinecraftDir(home string) string {
	return filepath.Join(home, "Library", "Application Support", "minecraft")
}
func discoverRuntimePaths(home, data, worker string) (py, mediaPy, imagePy, llama, voiceBase string) {
	resDir := filepath.Dir(worker)
	voiceBase = os.Getenv("LOCALAI_VOICE_ROOT")
	if voiceBase == "" {
		candidates := []string{
			filepath.Join(home, "LocalVoiceEngine"),
			filepath.Join(home, "Documents", "LocalVoiceEngine"),
		}
		if matches, err := filepath.Glob(filepath.Join(home, "Documents", "*", "*", "LocalVoiceEngine")); err == nil {
			candidates = append(candidates, matches...)
		}
		for _, c := range candidates {
			if exists(c) {
				voiceBase = c
				break
			}
		}
		if voiceBase == "" {
			voiceBase = data
		}
	}
	py = firstExecutable(
		os.Getenv("LOCALAI_PYTHON"),
		filepath.Join(resDir, "bin", "python3"),
		"/opt/homebrew/bin/python3",
		"/usr/local/bin/python3",
		lookPath("python3"),
		"/usr/bin/python3",
	)
	mediaPy = firstExecutable(
		os.Getenv("LOCALAI_MEDIA_PYTHON"),
		filepath.Join(voiceBase, ".venv", "bin", "python"),
		filepath.Join(data, ".voice-venv", "bin", "python"),
		py,
	)
	imagePy = firstExecutable(
		os.Getenv("LOCALAI_IMAGE_PYTHON"),
		filepath.Join(filepath.Dir(resDir), ".media-venv", "bin", "python"),
		filepath.Join(home, "Documents", "LocalAIStudio", ".media-venv", "bin", "python"),
		filepath.Join(data, ".media-venv", "bin", "python"),
		mediaPy,
	)
	llama = firstExecutable(
		os.Getenv("LOCALAI_LLAMA_SERVER"),
		filepath.Join(resDir, "bin", "llama-server"),
		"/opt/homebrew/bin/llama-server",
		"/usr/local/bin/llama-server",
		lookPath("llama-server"),
	)
	if llama == "" {
		llama = "llama-server"
	}
	return
}
