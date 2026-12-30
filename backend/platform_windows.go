//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	psapi                  = syscall.NewLazyDLL("psapi.dll")
	procGetDiskFreeSpaceEx = kernel32.NewProc("GetDiskFreeSpaceExW")
	procGlobalMemoryStatus = kernel32.NewProc("GlobalMemoryStatusEx")
	procOpenProcess        = kernel32.NewProc("OpenProcess")
	procGetExitCodeProcess = kernel32.NewProc("GetExitCodeProcess")
	procLockFileEx         = kernel32.NewProc("LockFileEx")
	procUnlockFileEx       = kernel32.NewProc("UnlockFileEx")
	procGetProcessMemInfo  = psapi.NewProc("GetProcessMemoryInfo")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func chipName() string {
	if v := strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER")); v != "" {
		return v
	}
	return "Windows " + runtime.GOARCH
}
func hasNvidiaCUDA() bool {
	if p, err := exec.LookPath("nvidia-smi.exe"); err == nil && p != "" {
		if out, err := exec.Command(p, "-L").Output(); err == nil && strings.Contains(string(out), "GPU ") {
			return true
		}
	}
	return false
}
func hasVulkanRuntime() bool {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	_, err := os.Stat(filepath.Join(sysRoot, "System32", "vulkan-1.dll"))
	return err == nil
}
func hasDirectMLRuntime() bool {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	_, err := os.Stat(filepath.Join(sysRoot, "System32", "DirectML.dll"))
	return err == nil
}
func acceleratorLabel(deps map[string]bool) string {
	if deps["llama_cuda"] {
		return "CUDA · llama.cpp"
	}
	if deps["llama_vulkan"] {
		return "Vulkan / CPU · llama.cpp"
	}
	return "CPU · llama.cpp"
}
func supportedBackends(deps map[string]bool) []map[string]any {
	cuda := deps["llama_cuda"]
	vulkan := deps["llama_vulkan"]
	dml := hasDirectMLRuntime()
	return []map[string]any{
		{"id": "cuda", "name": "NVIDIA CUDA (llama.cpp / PyTorch)", "available": cuda, "note": "Ускорение GGUF и медиа на видеокартах NVIDIA"},
		{"id": "vulkan", "name": "Vulkan (llama.cpp)", "available": vulkan, "note": "Кросс-вендорное GPU-ускорение GGUF на Windows (AMD / Intel / NVIDIA)"},
		{"id": "rocm", "name": "AMD HIP / ROCm", "available": false, "note": "Только при наличии устройства в llama-server"}, {"id": "directml", "name": "Windows DirectML", "available": dml, "note": "Системная библиотека DirectX 12 ML (при наличии совместимого runtime)"},
		{"id": "mlx", "name": "Apple MLX Audio", "available": false, "note": "Не поддерживается на Windows (доступен только на macOS Apple Silicon)"},
		{"id": "cpu", "name": "CPU Fallback (AVX2)", "available": true, "note": "Работает на любом x64 ПК без дискретного GPU"},
	}
}
func disk(p string) uint64 {
	ptr, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return 0
	}
	var avail, total, free uint64
	r, _, _ := procGetDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(ptr)), uintptr(unsafe.Pointer(&avail)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&free)))
	if r == 0 {
		return 0
	}
	return avail
}
func readMemStatus() (memoryStatusEx, bool) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&m)))
	return m, r != 0
}
func physicalMiB() int {
	if m, ok := readMemStatus(); ok && m.TotalPhys > 0 {
		return int(m.TotalPhys >> 20)
	}
	return 16384
}
func sysFreePct() int {
	if m, ok := readMemStatus(); ok && m.TotalPhys > 0 {
		return int((m.AvailPhys * 100) / m.TotalPhys)
	}
	return 50
}
func swapUsageMiB() int {
	// SystemPageFileInformation reports current pagefile usage in pages for
	// each pagefile. Query read-only; unsupported platforms fail closed.
	proc := syscall.NewLazyDLL("ntdll.dll").NewProc("NtQuerySystemInformation")
	buf := make([]byte, 65536)
	var needed uint32
	r, _, _ := proc.Call(18, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&needed)))
	if uint32(r) != 0 {
		return -1
	}
	used := uint64(0)
	for off := 0; ; {
		if off+16 > len(buf) {
			return -1
		}
		next := *(*uint32)(unsafe.Pointer(&buf[off]))
		used += uint64(*(*uint32)(unsafe.Pointer(&buf[off+8])))
		if next == 0 {
			break
		}
		if next < 16 || int(next) > len(buf)-off {
			return -1
		}
		off += int(next)
	}
	return int(used * uint64(os.Getpagesize()) >> 20)
}
func runtimeRSS(pid int) float64 {
	if pid <= 0 {
		return 0
	}
	const processQueryLimitedInformation = 0x1000
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return 0
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	var pmc processMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r, _, _ := procGetProcessMemInfo.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r == 0 {
		return 0
	}
	return float64(pmc.WorkingSetSize) / (1024 * 1024)
}
func terminateProcess(cmd *exec.Cmd, done chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	const processQueryLimitedInformation = 0x1000
	const stillActive = 259
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	var code uint32
	r, _, _ := procGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&code)))
	return r != 0 && code == stillActive
}
func openPartialFile(p string) (*os.File, func(), error) {
	if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return nil, nil, errors.New("Символьная ссылка отклонена")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, nil, err
	}
	var ov syscall.Overlapped
	// LOCKFILE_EXCLUSIVE_LOCK | LOCKFILE_FAIL_IMMEDIATELY = 0x00000002 | 0x00000001 = 3
	r, _, _ := procLockFileEx.Call(f.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if r == 0 {
		f.Close()
		return nil, nil, errors.New("Файл занят другой загрузкой")
	}
	return f, func() {
		var uov syscall.Overlapped
		procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&uov)))
		_ = f.Close()
	}, nil
}
func validPartialStat(st os.FileInfo, maxSize int64) bool {
	return st != nil && st.Mode().IsRegular() && st.Size() <= maxSize
}
func defaultDataDir(home string) string {
	if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
		return filepath.Join(dir, "Local AI Studio")
	}
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "Local AI Studio")
	}
	return filepath.Join(home, "AppData", "Local", "Local AI Studio")
}
func defaultMinecraftDir(home string) string {
	if appData := os.Getenv("APPDATA"); appData != "" {
		return filepath.Join(appData, ".minecraft")
	}
	return filepath.Join(home, "AppData", "Roaming", ".minecraft")
}
func discoverRuntimePaths(home, data, worker string) (py, mediaPy, imagePy, llama, voiceBase string) {
	resDir := filepath.Dir(worker)
	exeDir := resDir
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	voiceBase = os.Getenv("LOCALAI_VOICE_ROOT")
	if voiceBase == "" {
		voiceBase = data
	}
	localApp := os.Getenv("LOCALAPPDATA")
	progFiles := os.Getenv("ProgramFiles")
	py = firstExecutable(
		os.Getenv("LOCALAI_PYTHON"),
		filepath.Join(resDir, "python", "python.exe"),
		filepath.Join(exeDir, "python", "python.exe"),
		lookPath("python.exe"),
		lookPath("python3.exe"),
		filepath.Join(localApp, "Programs", "Python", "Python312", "python.exe"),
		filepath.Join(localApp, "Programs", "Python", "Python311", "python.exe"),
	)
	if py == "" {
		py = "python.exe"
	}
	mediaPy = firstExecutable(
		os.Getenv("LOCALAI_MEDIA_PYTHON"),
		filepath.Join(data, ".voice-venv", "Scripts", "python.exe"),
		py,
	)
	imagePy = firstExecutable(
		os.Getenv("LOCALAI_IMAGE_PYTHON"),
		filepath.Join(data, ".media-venv", "Scripts", "python.exe"),
		mediaPy,
	)
	llama = firstExecutable(
		os.Getenv("LOCALAI_LLAMA_SERVER"),
		filepath.Join(resDir, "bin", "llama-server.exe"),
		filepath.Join(exeDir, "bin", "llama-server.exe"),
		filepath.Join(exeDir, "llama-server.exe"),
		lookPath("llama-server.exe"),
		filepath.Join(localApp, "llama.cpp", "llama-server.exe"),
		filepath.Join(progFiles, "llama.cpp", "llama-server.exe"),
	)
	if llama == "" {
		llama = filepath.Join(resDir, "bin", "llama-server.exe")
	}
	// Suppress unused strconv import if needed
	_ = strconv.Itoa(0)
	return
}
