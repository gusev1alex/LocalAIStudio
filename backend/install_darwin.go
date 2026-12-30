package main

/*
#include <stdio.h>
#include <stdlib.h>
#include <errno.h>
static int exchange(const char *a,const char *b){return renamex_np(a,b,RENAME_SWAP)==0?0:errno;}
*/
import "C"
import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

func exchangeBundles(a, b string) error {
	x, y := C.CString(a), C.CString(b)
	defer C.free(unsafe.Pointer(x))
	defer C.free(unsafe.Pointer(y))
	if n := C.exchange(x, y); n != 0 {
		return syscall.Errno(n)
	}
	return nil
}
func configureHelper(c *exec.Cmd)  { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func restartClient(p string) error { return exec.Command("/usr/bin/open", p).Run() }
func cleanupHelper(p string)       { os.Remove(p); os.Remove(filepath.Dir(p)) }
func shareSession(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
}
