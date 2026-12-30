package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

// Windows cannot exchange two populated directories in one syscall.
// Wait for released handles and restore immediately on a failed second move.
func exchangeBundles(a, b string) error {
	tmp := a + ".moving-" + secret()[:12]
	if e := os.Rename(a, tmp); e != nil {
		return e
	}
	if e := os.Rename(b, a); e != nil {
		return errors.Join(e, os.Rename(tmp, a))
	}
	if e := os.Rename(tmp, b); e != nil {
		if undo := os.Rename(a, b); undo != nil {
			return errors.Join(e, undo)
		}
		return errors.Join(e, os.Rename(tmp, a))
	}
	return nil
}
func configureHelper(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x01000000 | 0x08000000, HideWindow: true}
}
func restartClient(p string) error {
	cmd := exec.Command(filepath.Join(p, "LocalAIStudio.exe"))
	cmd.Dir = p
	if e := cmd.Start(); e != nil {
		return e
	}
	time.Sleep(250 * time.Millisecond)
	return cmd.Process.Release()
}
func cleanupHelper(p string) {} // the running PE stays locked until process exit
func shareSession(f *os.File) error {
	var o syscall.Overlapped
	n, _, e := procLockFileEx.Call(f.Fd(), 1, 0, 1, 0, uintptr(unsafe.Pointer(&o)))
	if n == 0 {
		return e
	}
	return nil
}
