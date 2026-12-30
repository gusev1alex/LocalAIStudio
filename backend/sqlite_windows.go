//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

const (
	sqliteOK         = 0
	sqliteRow        = 100
	sqliteDone       = 101
	sqliteOpenRW     = 0x00000002
	sqliteOpenCreate = 0x00000004
	sqliteFullMutex  = 0x00010000
)

var (
	sqliteOnce sync.Once
	sqliteErr  error
	pOpenV2    *syscall.LazyProc
	pClose     *syscall.LazyProc
	pBusy      *syscall.LazyProc
	pErrmsg    *syscall.LazyProc
	pExec      *syscall.LazyProc
	pPrepareV2 *syscall.LazyProc
	pFinalize  *syscall.LazyProc
	pBindText  *syscall.LazyProc
	pBindInt64 *syscall.LazyProc
	pStep      *syscall.LazyProc
	pColCount  *syscall.LazyProc
	pColName   *syscall.LazyProc
	pColText   *syscall.LazyProc
	pColBytes  *syscall.LazyProc
)

func initSQLiteDLL() error {
	sqliteOnce.Do(func() {
		var dll *syscall.LazyDLL
		candidates := []string{"sqlite3.dll", "winsqlite3.dll"}
		if exe, err := os.Executable(); err == nil {
			candidates = append([]string{filepath.Join(filepath.Dir(exe), "sqlite3.dll")}, candidates...)
		}
		for _, name := range candidates {
			d := syscall.NewLazyDLL(name)
			if d.Load() == nil {
				dll = d
				break
			}
		}
		if dll == nil {
			sqliteErr = errors.New("SQLite DLL unavailable (sqlite3.dll / winsqlite3.dll)")
			return
		}
		pOpenV2 = dll.NewProc("sqlite3_open_v2")
		pClose = dll.NewProc("sqlite3_close")
		pBusy = dll.NewProc("sqlite3_busy_timeout")
		pErrmsg = dll.NewProc("sqlite3_errmsg")
		pExec = dll.NewProc("sqlite3_exec")
		pPrepareV2 = dll.NewProc("sqlite3_prepare_v2")
		pFinalize = dll.NewProc("sqlite3_finalize")
		pBindText = dll.NewProc("sqlite3_bind_text")
		pBindInt64 = dll.NewProc("sqlite3_bind_int64")
		pStep = dll.NewProc("sqlite3_step")
		pColCount = dll.NewProc("sqlite3_column_count")
		pColName = dll.NewProc("sqlite3_column_name")
		pColText = dll.NewProc("sqlite3_column_text")
		pColBytes = dll.NewProc("sqlite3_column_bytes")
	})
	return sqliteErr
}

type DB struct{ p uintptr }

func cstrBytes(s string) []byte { return append([]byte(s), 0) }
func goCStr(ptr uintptr) string {
	if ptr == 0 {
		return ""
	}
	var out []byte
	for i := uintptr(0); i < 1<<20; i++ {
		b := *(*byte)(unsafe.Pointer(ptr + i))
		if b == 0 {
			break
		}
		out = append(out, b)
	}
	return string(out)
}
func goCStrN(ptr uintptr, n int) string {
	if ptr == 0 || n <= 0 {
		return ""
	}
	return string(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), n))
}

func openSQLiteHandle(dir string) (*DB, error) {
	if err := initSQLiteDLL(); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dir, "history.sqlite3")
	cb := cstrBytes(dbPath)
	d := &DB{}
	r, _, _ := pOpenV2.Call(uintptr(unsafe.Pointer(&cb[0])), uintptr(unsafe.Pointer(&d.p)), sqliteOpenRW|sqliteOpenCreate|sqliteFullMutex, 0)
	if r != sqliteOK {
		return nil, d.err()
	}
	pBusy.Call(d.p, 5000)
	_ = os.Chmod(dbPath, 0600)
	return d, nil
}
func (d *DB) err() error {
	if d.p == 0 || pErrmsg == nil {
		return errors.New("SQLite: handle closed")
	}
	ptr, _, _ := pErrmsg.Call(d.p)
	return fmt.Errorf("SQLite: %s", goCStr(ptr))
}
func (d *DB) exec(sql string) error {
	cb := cstrBytes(sql)
	r, _, _ := pExec.Call(d.p, uintptr(unsafe.Pointer(&cb[0])), 0, 0, 0)
	if r != sqliteOK {
		return d.err()
	}
	return nil
}
func (d *DB) query(sql string, args ...any) ([]map[string]string, error) {
	cb := cstrBytes(sql)
	var st uintptr
	r, _, _ := pPrepareV2.Call(d.p, uintptr(unsafe.Pointer(&cb[0])), ^uintptr(0), uintptr(unsafe.Pointer(&st)), 0)
	if r != sqliteOK {
		return nil, d.err()
	}
	defer pFinalize.Call(st)
	transient := ^uintptr(0) // SQLITE_TRANSIENT = (sqlite3_destructor_type)-1
	for i, a := range args {
		idx := uintptr(i + 1)
		switch v := a.(type) {
		case string:
			var ptr uintptr
			b := []byte(v)
			if len(b) > 0 {
				ptr = uintptr(unsafe.Pointer(&b[0]))
			}
			rc, _, _ := pBindText.Call(st, idx, ptr, uintptr(len(b)), transient)
			if rc != sqliteOK {
				return nil, d.err()
			}
		case int:
			rc, _, _ := pBindInt64.Call(st, idx, uintptr(int64(v)))
			if rc != sqliteOK {
				return nil, d.err()
			}
		case int64:
			rc, _, _ := pBindInt64.Call(st, idx, uintptr(v))
			if rc != sqliteOK {
				return nil, d.err()
			}
		default:
			return nil, fmt.Errorf("unsupported parameter")
		}
	}
	out := []map[string]string{}
	for {
		rc, _, _ := pStep.Call(st)
		if rc == sqliteDone {
			return out, nil
		}
		if rc != sqliteRow {
			return nil, d.err()
		}
		row := map[string]string{}
		cnt, _, _ := pColCount.Call(st)
		for j := uintptr(0); j < cnt; j++ {
			np, _, _ := pColName.Call(st, j)
			vp, _, _ := pColText.Call(st, j)
			if vp != 0 {
				nb, _, _ := pColBytes.Call(st, j)
				row[goCStr(np)] = goCStrN(vp, int(int32(nb)))
			}
		}
		out = append(out, row)
	}
}
func (d *DB) close() {
	if d.p != 0 && pClose != nil {
		pClose.Call(d.p)
		d.p = 0
	}
}
