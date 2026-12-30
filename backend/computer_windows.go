//go:build windows

package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"unsafe"
)

//go:embed window.ps1
var automationScript string
var (
	user32              = syscall.NewLazyDLL("user32.dll")
	gdi32               = syscall.NewLazyDLL("gdi32.dll")
	procEnumWindows     = user32.NewProc("EnumWindows")
	procIsWindowVisible = user32.NewProc("IsWindowVisible")
	procIsWindow        = user32.NewProc("IsWindow")
	procGetWindowTextW  = user32.NewProc("GetWindowTextW")
	procGetClassNameW   = user32.NewProc("GetClassNameW")
	procGetWindowRect   = user32.NewProc("GetWindowRect")
	windowPID           = user32.NewProc("GetWindowThreadProcessId")
)

type winRect struct{ Left, Top, Right, Bottom int32 }
type windowsComputerDriver struct{}

func newPlatformComputerDriver() ComputerDriver { return &windowsComputerDriver{} }

func (d *windowsComputerDriver) Permissions() ComputerPermissions {
	return ComputerPermissions{
		Platform:        "windows",
		ScreenRecording: false,
		Accessibility:   true,
		UIAutomation:    true,
		Note:            "Windows Desktop / UI Automation доступны для окон текущего уровня UAC (UIPI блокирует ввод в окна с правами Администратора без повышения привилегий).",
	}
}

func (d *windowsComputerDriver) ListWindows() ([]WindowInfo, error) {
	var list []WindowInfo
	cb := syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		buf := make([]uint16, 256)
		n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n == 0 {
			return 1
		}
		title := strings.TrimSpace(syscall.UTF16ToString(buf[:n]))
		if title == "" {
			return 1
		}
		clsBuf := make([]uint16, 128)
		cn, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
		owner := syscall.UTF16ToString(clsBuf[:cn])
		var rc winRect
		r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
		if r == 0 {
			return 1
		}
		w := int(rc.Right - rc.Left)
		h := int(rc.Bottom - rc.Top)
		if w < 120 || h < 80 || isSensitiveWindow(owner, title) {
			return 1
		}
		var pid uint32
		windowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		list = append(list, WindowInfo{PID: int(pid),
			ID:     int(hwnd),
			Owner:  owner,
			Title:  title,
			Bounds: [4]int{int(rc.Left), int(rc.Top), w, h},
		})
		return 1
	})
	procEnumWindows.Call(cb, 0)
	return list, nil
}

func (d *windowsComputerDriver) CaptureWindow(id int) ([]byte, WindowInfo, error) {
	return nil, WindowInfo{}, errors.New("UI Automation only")
}
func (d *windowsComputerDriver) access(w WindowInfo, a GUIAction) (json.RawMessage, error) {
	return accessWindow(w, a, automationScript)
}
func (d *windowsComputerDriver) ActWindow(w WindowInfo, a GUIAction) error {
	_, e := d.access(w, a)
	return e
}
