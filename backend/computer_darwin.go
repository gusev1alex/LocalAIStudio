//go:build darwin

package main

/*
#cgo LDFLAGS: -framework CoreGraphics -framework ApplicationServices -framework CoreFoundation
#include <CoreGraphics/CoreGraphics.h>
#include <ApplicationServices/ApplicationServices.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>

static int hasScreenAccess(void) {
	return CGPreflightScreenCaptureAccess() ? 1 : 0;
}
static int hasAXAccess(void) {
	return AXIsProcessTrusted() ? 1 : 0;
}
*/
import "C"
import (
	"encoding/json"
	"errors"

	"os/exec"
)

type darwinComputerDriver struct{}

func newPlatformComputerDriver() ComputerDriver { return &darwinComputerDriver{} }

func (d *darwinComputerDriver) Permissions() ComputerPermissions {
	sr := C.hasScreenAccess() == 1
	ax := C.hasAXAccess() == 1
	note := "Системные настройки macOS → Конфиденциальность и безопасность → Запись экрана и Универсальный доступ."
	if sr && ax {
		note = "Разрешения macOS Screen Recording и Accessibility активны. Доступ открывается только к выбранному окну."
	}
	return ComputerPermissions{
		Platform:        "darwin",
		ScreenRecording: sr,
		Accessibility:   ax,
		UIAutomation:    ax,
		Note:            note,
	}
}

func (d *darwinComputerDriver) ListWindows() ([]WindowInfo, error) {
	return listDarwinWindowsCGO()
}

func listDarwinWindowsCGO() ([]WindowInfo, error) {
	raw, err := exec.Command("/usr/bin/python3", "-I", "-S", "-c", `
import json, ctypes, ctypes.util
cg = ctypes.cdll.LoadLibrary(ctypes.util.find_library("CoreGraphics"))
cf = ctypes.cdll.LoadLibrary(ctypes.util.find_library("CoreFoundation"))
cf.CFPropertyListCreateData.restype = ctypes.c_void_p
cf.CFPropertyListCreateData.argtypes = [ctypes.c_void_p, ctypes.c_void_p, ctypes.c_long, ctypes.c_ulong, ctypes.c_void_p]
cf.CFDataGetLength.restype = ctypes.c_long
cf.CFDataGetLength.argtypes = [ctypes.c_void_p]
cf.CFDataGetBytePtr.restype = ctypes.c_void_p
cf.CFDataGetBytePtr.argtypes = [ctypes.c_void_p]
cf.CFRelease.argtypes = [ctypes.c_void_p]
cg.CGWindowListCopyWindowInfo.restype = ctypes.c_void_p
cg.CGWindowListCopyWindowInfo.argtypes = [ctypes.c_uint32, ctypes.c_uint32]
arr = cg.CGWindowListCopyWindowInfo(1 | 16, 0)
if not arr:
    print("[]")
else:
    data = cf.CFPropertyListCreateData(None, arr, 100, 0, None)
    cf.CFRelease(arr)
    if not data:
        print("[]")
    else:
        import plistlib
        n = cf.CFDataGetLength(data)
        ptr = cf.CFDataGetBytePtr(data)
        buf = ctypes.string_at(ptr, n)
        cf.CFRelease(data)
        items = plistlib.loads(buf)
        out = []
        for w in items:
            if w.get("kCGWindowLayer", 0) != 0:
                continue
            b = w.get("kCGWindowBounds", {})
            width, height = int(b.get("Width", 0)), int(b.get("Height", 0))
            if width < 120 or height < 80:
                continue
            owner = str(w.get("kCGWindowOwnerName", "")).strip()
            title = str(w.get("kCGWindowName", "")).strip()
            wid = int(w.get("kCGWindowNumber", 0))
            if wid > 0 and owner and title:
                out.append({"pid":int(w.get("kCGWindowOwnerPID",0)), "id": wid, "owner": owner, "title": title or owner, "bounds": [int(b.get("X", 0)), int(b.get("Y", 0)), width, height]})
        print(json.dumps(out))
`).Output()
	if err != nil {
		return []WindowInfo{}, nil
	}
	var all []WindowInfo
	if json.Unmarshal(raw, &all) != nil {
		return []WindowInfo{}, nil
	}
	filtered := make([]WindowInfo, 0, len(all))
	for _, w := range all {
		if !isSensitiveWindow(w.Owner, w.Title) {
			filtered = append(filtered, w)
		}
	}
	return filtered, nil
}

func (d *darwinComputerDriver) CaptureWindow(id int) ([]byte, WindowInfo, error) {
	return nil, WindowInfo{}, errors.New("Accessibility only")
}
func (d *darwinComputerDriver) access(w WindowInfo, a GUIAction) (json.RawMessage, error) {
	if C.hasAXAccess() != 1 || C.hasScreenAccess() != 1 {
		return nil, errors.New("Нужны разрешения Accessibility и Запись экрана")
	}
	return accessWindow(w, a, "")
}
func (d *darwinComputerDriver) ActWindow(w WindowInfo, a GUIAction) error {
	_, e := d.access(w, a)
	return e
}
