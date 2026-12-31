//go:build windows

package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// A statically linked, CGo-free driver avoids Windows DLL search-path ambiguity
// and keeps the same on-disk SQLite/FTS5 schema as the native macOS driver.
type DB struct{ p *sql.DB }

func openSQLiteHandle(dir string) (*DB, error) {
	dbPath := filepath.Join(dir, "history.sqlite3")
	p, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	// Existing transaction helpers use separate BEGIN/COMMIT and query calls.
	// Pin all operations to the same connection and preserve ordering.
	p.SetMaxOpenConns(1)
	p.SetMaxIdleConns(1)
	if err = p.Ping(); err != nil {
		p.Close()
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	d := &DB{p: p}
	if err = d.exec("PRAGMA busy_timeout=5000"); err != nil {
		d.close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0600)
	return d, nil
}

func (d *DB) exec(statement string) error {
	if d == nil || d.p == nil {
		return fmt.Errorf("SQLite: handle closed")
	}
	if _, err := d.p.Exec(statement); err != nil {
		return fmt.Errorf("SQLite: %w", err)
	}
	return nil
}

func (d *DB) query(statement string, args ...any) ([]map[string]string, error) {
	if d == nil || d.p == nil {
		return nil, fmt.Errorf("SQLite: handle closed")
	}
	rows, err := d.p.Query(statement, args...)
	if err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]string{}
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		destinations := make([]any, len(columns))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, fmt.Errorf("SQLite: %w", err)
		}
		row := make(map[string]string, len(columns))
		for i, name := range columns {
			if values[i].Valid {
				row[name] = values[i].String
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	return out, nil
}

func (d *DB) close() {
	if d != nil && d.p != nil {
		_ = d.p.Close()
		d.p = nil
	}
}
