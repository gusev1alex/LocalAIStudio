package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed packs.json
var manifest []byte

type asset struct {
	URL, Name, SHA string
	Size           int64
	path           string
}

func (s *Studio) setupPacks(dir string) {
	var pins map[string][]asset
	if err := json.Unmarshal(manifest, &pins); err != nil {
		panic(err)
	}
	for i := range s.models {
		m := &s.models[i]
		switch m.ID {
		case "sd15":
			m.Path = filepath.Join(dir, "sd15-fp16")
		case "motion":
			m.Path = filepath.Join(dir, "animatediff-lightning")
		}
		for _, a := range pins[m.ID] {
			a.path = filepath.Join(m.Path, a.Name)
			if m.Kind == "chat" {
				if len(pins[m.ID]) == 1 {
					a.path = m.Path
				} else {
					a.path = filepath.Join(filepath.Dir(m.Path), a.Name)
				}
			}
			m.files = append(m.files, a)
		}
		if m.ID == "motion" {
			base, _ := s.find("sd15")
			m.files = append(append([]asset{}, base.files...), m.files...)
		}
		if len(m.files) > 0 {
			m.Size = 0
			for _, a := range m.files {
				m.Size += a.Size
			}
		} else if st, e := os.Stat(m.Path); e == nil {
			if st.IsDir() {
				m.Size = 0
				filepath.WalkDir(m.Path, func(p string, d os.DirEntry, e error) error {
					if e == nil && !d.IsDir() {
						if info, err := os.Stat(p); err == nil {
							m.Size += info.Size()
						}
					}
					return nil
				})
			} else {
				m.Size = st.Size()
			}
		}
	}
}
func fileSize(p string) int64 {
	if st, e := os.Lstat(p); e == nil && st.Mode().IsRegular() {
		return st.Size()
	}
	return -1
}
func (a asset) partial() string { return a.path + ".part" }
func (m Model) remaining() (int64, bool) {
	var left int64
	ok := true
	for _, a := range m.files {
		if fileSize(a.path) == a.Size {
			continue
		}
		ok = false
		n := fileSize(a.partial())
		if n < 0 || n > a.Size {
			n = 0
		}
		left += a.Size - n
	}
	return left, ok
}
func checkFile(ctx context.Context, p string, a asset) error {
	if fileSize(p) != a.Size {
		return errors.New("Размер файла не совпадает")
	}
	f, e := os.Open(p)
	if e != nil {
		return e
	}
	defer f.Close()
	return checkOpenFile(ctx, f, a)
}

// Verify the exact open handle. Windows byte-range locks correctly prevent
// opening a second handle for a partial download while its writer owns the lock.
func checkOpenFile(ctx context.Context, f *os.File, a asset) error {
	st, e := f.Stat()
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() || st.Size() != a.Size {
		return errors.New("Размер файла не совпадает")
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil {
		return e
	}
	h := sha256.New()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, e = io.CopyN(h, f, 4<<20)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA {
		return errDigest
	}
	return nil
}

var errDigest = errors.New("SHA-256 не совпадает. Повторите загрузку")

func (s *Studio) download(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "POST only")
		return
	}
	var q struct {
		ID             string
		Cancel, Verify bool
	}
	if decode(r, 1024, &q) != nil {
		fail(w, 400, "Некорректный запрос")
		return
	}
	m, e := s.find(q.ID)
	if e != nil || len(m.files) == 0 {
		fail(w, 400, "Нет пакета для этой модели")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if q.Cancel {
		if _, ok := s.downloads[q.ID]; ok {
			s.cancelDownload()
		}
		writeJSON(w, 200, true)
		return
	}
	if len(s.downloads) > 0 {
		fail(w, 409, "Дождитесь завершения текущей загрузки")
		return
	}
	left, complete := m.remaining()
	if !q.Verify && !complete && disk(s.data) < uint64(left)+(3<<30) {
		fail(w, 409, "Недостаточно места с резервом 3 ГиБ")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelDownload = cancel
	s.downloads[m.ID] = 0
	delete(s.downloadErr, m.ID)
	go func() {
		defer cancel()
		var err error
		var done int64
		for _, a := range m.files {
			if ctx.Err() != nil {
				err = ctx.Err()
				break
			}
			if q.Verify {
				err = checkFile(ctx, a.path, a)
			} else {
				err = s.transfer(ctx, a, func(n int64) { s.mu.Lock(); s.downloads[m.ID] = done + n; s.mu.Unlock() })
			}
			if err != nil {
				break
			}
			done += a.Size
			s.mu.Lock()
			s.downloads[m.ID] = done
			s.mu.Unlock()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.downloads, m.ID)
		switch {
		case ctx.Err() != nil:
			s.downloadErr[m.ID] = "Остановлено · прогресс сохранён"
		case err != nil:
			s.downloadErr[m.ID] = err.Error()
		default:
			s.downloadErr[m.ID] = "SHA-256 проверен · локальные веса"
		}
	}()
	writeJSON(w, 202, true)
}
func (s *Studio) transfer(ctx context.Context, a asset, progress func(int64)) error {
	if _, e := os.Lstat(a.path); e == nil {
		if err := checkFile(ctx, a.path, a); err != nil {
			return fmt.Errorf("%s уже существует и не прошёл проверку. Файл сохранён", a.Name)
		}
		return nil
	} else if !os.IsNotExist(e) {
		return e
	}
	if e := os.MkdirAll(filepath.Dir(a.path), 0700); e != nil {
		return e
	}
	p := a.partial()
	f, closePartial, e := openPartialFile(p)
	if e != nil {
		return e
	}
	closed := false
	defer func() {
		if !closed {
			closePartial()
		}
	}()
	st, e := f.Stat()
	if e != nil || !validPartialStat(st, a.Size) {
		return errors.New("Недопустимый частичный файл")
	}
	offset := st.Size()
	progress(offset)
	if offset < a.Size {
		req, e := http.NewRequestWithContext(ctx, "GET", a.URL, nil)
		if e != nil {
			return e
		}
		req.Header.Set("Accept-Encoding", "identity")
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		}
		client := &http.Client{Timeout: 90 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			h := r.URL.Hostname()
			if r.URL.Scheme != "https" || len(via) > 8 || !(h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co") || strings.HasSuffix(h, ".hf.co")) {
				return errors.New("Недопустимое перенаправление")
			}
			return nil
		}}
		resp, e := client.Do(req)
		if e != nil {
			return errors.New("Ошибка соединения. Можно продолжить загрузку")
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case 206:
			if resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, a.Size-1, a.Size) {
				return errors.New("Сервер вернул неверный диапазон")
			}
		case 200:
			offset = 0
		default:
			return fmt.Errorf("Загрузка: HTTP %d", resp.StatusCode)
		}
		if resp.ContentLength >= 0 && resp.ContentLength != a.Size-offset {
			return errors.New("Сервер указал неверный размер")
		}
		if offset == 0 {
			if e = f.Truncate(0); e != nil {
				return e
			}
		}
		if _, e = f.Seek(offset, 0); e != nil {
			return e
		}
		buf := make([]byte, 512<<10)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				if offset+int64(n) > a.Size || disk(s.data) < (3<<30)+uint64(n) {
					return errors.New("Недостаточно места или превышен размер файла")
				}
				if _, e = f.Write(buf[:n]); e != nil {
					return e
				}
				offset += int64(n)
				progress(offset)
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = checkOpenFile(ctx, f, a); e != nil {
		if errors.Is(e, errDigest) {
			_ = f.Truncate(0)
		}
		return e
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	opened, statErr := f.Stat()
	current, pathErr := os.Lstat(p)
	if statErr != nil || pathErr != nil || !current.Mode().IsRegular() || !os.SameFile(opened, current) {
		return errors.New("Временный файл изменился во время проверки")
	}
	if e = os.Link(p, a.path); e != nil {
		return e
	}
	// The final hard link is installed atomically while the verified partial
	// is still locked. On Windows deletion of .part is prohibited until the
	// original file handle closes. Never delete an unrelated replacement.
	final, statErr := os.Lstat(a.path)
	if statErr != nil || !final.Mode().IsRegular() || !os.SameFile(opened, final) {
		return errors.New("Установленный файл не совпадает с проверенным")
	}
	closePartial()
	closed = true
	if current, pathErr = os.Lstat(p); pathErr == nil && os.SameFile(opened, current) {
		_ = os.Remove(p) // a verified final file remains even if cleanup has to wait
	}
	return nil
}

// Never load an unverified managed model, including files left by other versions.
// Reuse only within this backend lifetime and invalidate on file changes.
func (s *Studio) checkPack(ctx context.Context, m Model) error {
	for _, a := range m.files {
		st, e := os.Lstat(a.path)
		if e != nil || !st.Mode().IsRegular() || st.Size() != a.Size {
			return fmt.Errorf("Нет полного файла %s", a.Name)
		}
		if v, ok := s.verified.Load(a.path); ok {
			old := v.(os.FileInfo)
			if os.SameFile(st, old) && st.ModTime() == old.ModTime() {
				continue
			}
		}
		if e = checkFile(ctx, a.path, a); e != nil {
			return e
		}
		s.verified.Store(a.path, st)
	}
	return nil
}
