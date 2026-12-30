package main

import (
	"os"
	"syscall"
)

func singleLink(f *os.File, st os.FileInfo) bool { return st.Sys().(*syscall.Stat_t).Nlink == 1 }
