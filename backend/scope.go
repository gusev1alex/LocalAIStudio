package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var refused = errors.New("Недоступный путь, ссылка или защищённое содержимое")
var privateData = regexp.MustCompile("(?i)(-----BEGIN [^\\n]*PRIVATE KEY|(?:password|passwd|secret|authorization|api[_-]?key|access[_-]?token|пароль)[\"' ]*[:=]|gh[pousr]_[a-z0-9]{20,}|sk-[a-z0-9_-]{20,}|AKIA[A-Z0-9]{16})")

func scoped(r *os.Root, p string) error {
	if !filepath.IsLocal(p) || strings.ContainsAny(p, ":\\\x00") || !fs.ValidPath(p) || isSensitivePathName(p) {
		return refused
	}
	cur := "."
	for _, part := range strings.Split(p, "/") {
		if part != "." && (strings.HasPrefix(part, ".") || strings.TrimRight(part, ". ") != part) {
			return refused
		}
		cur = filepath.Join(cur, part)
		st, e := r.Lstat(cur)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || st.Mode()&os.ModeSymlink != 0 || (!st.Mode().IsRegular() && !st.IsDir()) {
			return refused
		}
	}
	return nil
}
func readBounded(r *os.Root, p string, limit int64) ([]byte, error) {
	if scoped(r, p) != nil {
		return nil, refused
	}
	before, e := r.Lstat(p)
	if e != nil || !before.Mode().IsRegular() || before.Size() > limit {
		return nil, refused
	}
	f, e := r.Open(p)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !os.SameFile(before, st) || !singleLink(f, st) {
		return nil, refused
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, refused
	}
	return b, nil
}
func readText(r *os.Root, p string) (string, error) {
	b, e := readBounded(r, p, 256<<10)
	if e != nil || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 || privateData.Match(b) {
		return "", refused
	}
	return string(b), nil
}
func insertBytes(r *os.Root, p string, b []byte, previous string) error {
	if p == "." || scoped(r, p) != nil {
		return refused
	}
	if e := r.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	tmp := "las-" + secret()
	f, e := r.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer r.Remove(tmp)
	_, e = f.Write(b)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if previous == "" {
		return r.Link(tmp, p)
	}
	old, e := readText(r, p)
	if e != nil || digest(old) != previous {
		return errors.New("Файл изменился после просмотра")
	}
	return r.Rename(tmp, p)
}
func digest(t string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(t))) }

type editRequest struct{ Path, Before, After, Content string }

func changeFile(r *os.Root, tool string, args json.RawMessage, approved string) (string, int, error) {
	var q editRequest
	if json.Unmarshal(args, &q) != nil || scoped(r, q.Path) != nil || q.Path == "." {
		return "", -1, refused
	}
	old := ""
	exists := false
	if _, e := r.Lstat(q.Path); !os.IsNotExist(e) {
		old, e = readText(r, q.Path)
		if e != nil {
			return "", -1, e
		}
		exists = true
	}
	if tool == "delete_file" {
		if !exists || approved != digest(old) {
			return "", -1, refused
		}
		to := ".las-trash-" + secret()[:12]
		if e := r.Rename(q.Path, to); e != nil {
			return "", -1, e
		}
		return "Moved to " + to, 0, nil
	}
	if tool == "patch_file" || tool == "diff_file" {
		if !exists || q.Before == "" || strings.Count(old, q.Before) != 1 {
			return "", -1, errors.New("before должен совпасть ровно один раз")
		}
		q.Content = strings.Replace(old, q.Before, q.After, 1)
		if tool == "diff_file" {
			return fmt.Sprintf("--- %s\n+++ %s\n-%s\n+%s", q.Path, q.Path, strings.ReplaceAll(q.Before, "\n", "\n-"), strings.ReplaceAll(q.After, "\n", "\n+")), 0, nil
		}
	}
	if len(q.Content) > 512<<10 || privateData.MatchString(q.Content) || exists != (approved != "") {
		return "", -1, refused
	}
	if e := insertBytes(r, q.Path, []byte(q.Content), approved); e != nil {
		return "", -1, e
	}
	return fmt.Sprintf("OK %s (%d bytes)", q.Path, len(q.Content)), 0, nil
}
func inspectFiles(r *os.Root, tool string, args json.RawMessage) (string, int, error) {
	var q struct{ Path, Query string }
	if json.Unmarshal(args, &q) != nil {
		return "", -1, refused
	}
	if q.Path == "" {
		q.Path = "."
	}
	if scoped(r, q.Path) != nil {
		return "", -1, refused
	}
	rows := []string{}
	switch tool {
	case "read_file":
		txt, e := readText(r, q.Path)
		if e != nil {
			return "", -1, e
		}
		rows = append(rows, txt)
	case "list_dir":
		f, e := r.Open(q.Path)
		if e != nil {
			return "", -1, e
		}
		defer f.Close()
		entries, e := f.ReadDir(300)
		if e != nil && e != io.EOF {
			return "", -1, e
		}
		for _, d := range entries {
			if scoped(r, d.Name()) == nil && d.Type()&os.ModeSymlink == 0 {
				name := d.Name()
				if d.IsDir() {
					name += "/"
				}
				rows = append(rows, name)
			}
		}
	case "search_files":
		if q.Query == "" || len(q.Query) > 160 {
			return "", -1, refused
		}
		n := 0
		fs.WalkDir(r.FS(), q.Path, func(path string, d fs.DirEntry, e error) error {
			n++
			if n > 1500 || len(rows) >= 40 {
				return fs.SkipAll
			}
			if e != nil {
				return nil
			}
			if scoped(r, path) != nil || d.Name() == "node_modules" || d.Name() == "build" {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				txt, e := readText(r, path)
				if e == nil {
					for i, l := range strings.Split(txt, "\n") {
						if strings.Contains(strings.ToLower(l), strings.ToLower(q.Query)) {
							rows = append(rows, fmt.Sprintf("%s:%d %s", path, i+1, truncateStr(l, 300)))
							if len(rows) >= 40 {
								break
							}
						}
					}
				}
			}
			return nil
		})
	}
	b, _ := json.Marshal(rows)
	return "<untrusted_data>" + string(b) + "</untrusted_data>", 0, nil
}
func checkedCommand(ctx context.Context, r *os.Root, raw json.RawMessage) (string, int, error) {
	var q struct {
		Program, Cwd string
		Args         []string
	}
	if json.Unmarshal(raw, &q) != nil || q.Cwd != "" && q.Cwd != "." {
		return "", -1, refused
	}
	a := q.Args
	files := []string{}
	ext := ""
	switch {
	case len(a) == 1 && a[0] == "--version" && (q.Program == "java" || q.Program == "javac" || q.Program == "python3" || q.Program == "git"):
	case q.Program == "go" && len(a) == 1 && a[0] == "version":
	case q.Program == "python3" && len(a) >= 3 && a[0] == "-m" && a[1] == "py_compile":
		files = a[2:]
		ext = ".py"
		a = []string{"-I", "-S", "-m", "py_compile"}
	case q.Program == "javac" && len(a) > 0:
		files = a
		ext = ".java"
		a = []string{"-proc:none", "-d", "."}
	default:
		return "", -1, errors.New("Только версия, python3 -m py_compile или javac с исходниками")
	}
	if len(files) > 16 {
		return "", -1, refused
	}
	dir, e := os.MkdirTemp("", "studio-compile-")
	if e != nil {
		return "", -1, e
	}
	defer os.RemoveAll(dir)
	for _, p := range files {
		txt, e := readText(r, p)
		if e != nil || filepath.Ext(p) != ext || !regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_./-]*$").MatchString(p) {
			return "", -1, refused
		}
		if e := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0700); e != nil {
			return "", -1, e
		}
		if e := os.WriteFile(filepath.Join(dir, p), []byte(txt), 0600); e != nil {
			return "", -1, e
		}
		a = append(a, p)
	}
	bin, e := resolveAllowedExecutable(dir, q.Program)
	if e != nil || !filepath.IsAbs(bin) || strings.HasPrefix(strings.ToLower(bin), strings.ToLower(r.Name())+string(os.PathSeparator)) {
		return "", -1, refused
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, bin, a...)
	c.Dir = dir
	c.Env = []string{"HOME=" + dir, "PATH=" + filepath.Dir(bin), "SystemRoot=" + os.Getenv("SystemRoot"), "TMPDIR=" + dir, "TEMP=" + dir, "TMP=" + dir}
	buf := cappedBuffer{new(bytes.Buffer), 8000}
	c.Stderr = &buf
	c.Stdout = &buf
	e = c.Run()
	if e != nil {
		return "", -1, fmt.Errorf("%w %s", e, buf.buf.String())
	}
	return buf.buf.String(), 0, nil
}
