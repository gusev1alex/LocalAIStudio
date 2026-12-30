//go:build darwin

package main

/*
#cgo LDFLAGS: -lsqlite3
#include <sqlite3.h>
#include <stdlib.h>
static int bindtext(sqlite3_stmt *s,int i,const char *v,int n){return sqlite3_bind_text(s,i,v,n,SQLITE_TRANSIENT);}
*/
import "C"
import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"
)

type DB struct{ p *C.sqlite3 }

func openSQLiteHandle(dir string) (*DB, error) {
	dbPath := filepath.Join(dir, "history.sqlite3")
	p := C.CString(dbPath)
	defer C.free(unsafe.Pointer(p))
	d := &DB{}
	if C.sqlite3_open_v2(p, &d.p, C.SQLITE_OPEN_READWRITE|C.SQLITE_OPEN_CREATE|C.SQLITE_OPEN_FULLMUTEX, nil) != C.SQLITE_OK {
		return nil, d.err()
	}
	C.sqlite3_busy_timeout(d.p, 5000)
	_ = os.Chmod(dbPath, 0600)
	return d, nil
}
func (d *DB) err() error { return fmt.Errorf("SQLite: %s", C.GoString(C.sqlite3_errmsg(d.p))) }
func (d *DB) exec(sql string) error {
	p := C.CString(sql)
	defer C.free(unsafe.Pointer(p))
	if C.sqlite3_exec(d.p, p, nil, nil, nil) != C.SQLITE_OK {
		return d.err()
	}
	return nil
}
func (d *DB) query(sql string, args ...any) ([]map[string]string, error) {
	c := C.CString(sql)
	defer C.free(unsafe.Pointer(c))
	var st *C.sqlite3_stmt
	if C.sqlite3_prepare_v2(d.p, c, -1, &st, nil) != C.SQLITE_OK {
		return nil, d.err()
	}
	defer C.sqlite3_finalize(st)
	for i, a := range args {
		switch v := a.(type) {
		case string:
			p := C.CString(v)
			r := C.bindtext(st, C.int(i+1), p, C.int(len(v)))
			C.free(unsafe.Pointer(p))
			if r != C.SQLITE_OK {
				return nil, d.err()
			}
		case int:
			if C.sqlite3_bind_int64(st, C.int(i+1), C.sqlite3_int64(v)) != C.SQLITE_OK {
				return nil, d.err()
			}
		case int64:
			if C.sqlite3_bind_int64(st, C.int(i+1), C.sqlite3_int64(v)) != C.SQLITE_OK {
				return nil, d.err()
			}
		default:
			return nil, fmt.Errorf("unsupported parameter")
		}
	}
	out := []map[string]string{}
	for {
		r := C.sqlite3_step(st)
		if r == C.SQLITE_DONE {
			return out, nil
		}
		if r != C.SQLITE_ROW {
			return nil, d.err()
		}
		row := map[string]string{}
		for j := C.int(0); j < C.sqlite3_column_count(st); j++ {
			name := C.GoString(C.sqlite3_column_name(st, j))
			v := C.sqlite3_column_text(st, j)
			if v != nil {
				row[name] = C.GoStringN((*C.char)(unsafe.Pointer(v)), C.sqlite3_column_bytes(st, j))
			}
		}
		out = append(out, row)
	}
}
func (d *DB) close() { C.sqlite3_close(d.p) }
