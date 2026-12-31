package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const hfOrigin = "https://huggingface.co"
const hfPageSize = "30"
const hfResponseLimit = 16 << 20
const hfMaxModelBytes = int64(4) << 40

// Public Hub requests deliberately use no saved credentials or arbitrary URLs.
// A repo/file name is data, never passed to a shell or used as a local path.
type hfAPI struct{ client *http.Client }

func publicHFAPI() hfAPI {
	return hfAPI{client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 || !hfAPIURL(r.URL) {
			return errors.New("Недопустимое перенаправление Hugging Face")
		}
		return nil
	}}}
}
func hfAPIURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.Host == "huggingface.co" && u.User == nil && u.Fragment == "" && (u.Path == "/api/models" || strings.HasPrefix(u.Path, "/api/models/"))
}
func (a hfAPI) get(ctx context.Context, endpoint string, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil || !hfAPIURL(req.URL) {
		return nil, errors.New("Некорректный адрес каталога")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "LocalAIStudio/HubCatalog")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, errors.New("Не удалось связаться с Hugging Face")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200:
	case 401, 403:
		return nil, errors.New("Репозиторий недоступен без авторизации или согласия на условия")
	case 404:
		return nil, errors.New("Репозиторий или версия не найдены")
	case 429:
		return nil, errors.New("Hugging Face ограничил частоту запросов. Повторите позже.")
	default:
		return nil, fmt.Errorf("Hugging Face: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, hfResponseLimit+1))
	if err != nil || len(data) > hfResponseLimit {
		return nil, errors.New("Ответ каталога слишком большой")
	}
	if err = json.Unmarshal(data, out); err != nil {
		return nil, errors.New("Некорректный ответ Hugging Face")
	}
	return resp.Header, nil
}

var hfRepoSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,95}$`)
var hfCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var hfDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var hfSplit = regexp.MustCompile(`(?i)-[0-9]{5}-of-[0-9]{5}\.gguf$`)
var hfQuantName = regexp.MustCompile(`(?i)(?:^|[. _-])((?:IQ|TQ|Q)[0-9]+(?:_[A-Z0-9]+)*|BF16|FP16|FP32|F16|F32)(?:[. _-]|$)`)

func validHFRepo(s string) bool {
	parts := strings.Split(s, "/")
	if len(parts) < 1 || len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		if !hfRepoSegment.MatchString(part) || strings.Contains(part, "..") || strings.Contains(part, "--") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, "-") {
			return false
		}
	}
	return true
}
func validHFFile(s string) bool {
	if len(s) == 0 || len(s) > 1024 || path.Clean(s) != s || strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\\:%?#") {
		return false
	}
	for _, p := range strings.Split(s, "/") {
		if p == "" || p == "." || p == ".." {
			return false
		}
		for _, r := range p {
			if unicode.IsControl(r) {
				return false
			}
		}
	}
	return true
}
func hfEscapePath(s string) string {
	p := strings.Split(s, "/")
	for i := range p {
		p[i] = url.PathEscape(p[i])
	}
	return strings.Join(p, "/")
}
func hfQuant(file string) string {
	if p := hfQuantName.FindStringSubmatch(strings.TrimSuffix(path.Base(file), path.Ext(file))); len(p) > 1 {
		return strings.ToUpper(p[1])
	}
	return "GGUF · неизвестно"
}

type hfMetadata struct {
	ID        string          `json:"id"`
	ModelID   string          `json:"modelId"`
	SHA       string          `json:"sha"`
	Pipeline  string          `json:"pipeline_tag"`
	Library   string          `json:"library_name"`
	Downloads int64           `json:"downloads"`
	Likes     int64           `json:"likes"`
	Private   bool            `json:"private"`
	Gated     json.RawMessage `json:"gated"`
	Tags      []string        `json:"tags"`
	GGUF      json.RawMessage `json:"gguf"`
	Disabled  bool            `json:"disabled"`
	Siblings  []struct {
		Name string `json:"rfilename"`
		Size int64  `json:"size"`
		LFS  struct {
			SHA  string `json:"sha256"`
			Size int64  `json:"size"`
		} `json:"lfs"`
	} `json:"siblings"`
}

func (m hfMetadata) repoID() string {
	if m.ID != "" {
		return m.ID
	}
	return m.ModelID
}
func (m hfMetadata) gated() bool {
	v := strings.TrimSpace(string(m.Gated))
	return v != "" && v != "false" && v != "null"
}
func (m hfMetadata) gguf() bool {
	if m.Library == "gguf" || (len(m.GGUF) > 0 && string(m.GGUF) != "null" && string(m.GGUF) != "false") {
		return true
	}
	for _, t := range m.Tags {
		if t == "gguf" {
			return true
		}
	}
	for _, f := range m.Siblings {
		if strings.EqualFold(path.Ext(f.Name), ".gguf") {
			return true
		}
	}
	return false
}

type HFModel struct {
	ID        string `json:"id"`
	Pipeline  string `json:"pipeline_tag"`
	Library   string `json:"library_name"`
	Downloads int64  `json:"downloads"`
	Likes     int64  `json:"likes"`
	Gated     bool   `json:"gated"`
	Private   bool   `json:"private"`
	GGUF      bool   `json:"gguf"`
	Disabled  bool   `json:"disabled"`
}

func (m hfMetadata) summary() HFModel {
	return HFModel{m.repoID(), m.Pipeline, m.Library, m.Downloads, m.Likes, m.gated(), m.Private, m.gguf(), m.Disabled}
}

type HFSearch struct {
	Models     []HFModel `json:"models"`
	NextCursor string    `json:"next_cursor"`
}

func hfNext(h http.Header) string {
	for _, line := range h.Values("Link") {
		for _, part := range strings.Split(line, ",") {
			part = strings.TrimSpace(part)
			i := strings.Index(part, ">")
			if i < 1 || !strings.HasPrefix(part, "<") || !strings.Contains(part[i+1:], `rel="next"`) {
				continue
			}
			u, e := url.Parse(part[1:i])
			if e != nil || !hfAPIURL(u) || u.Path != "/api/models" {
				continue
			}
			c := u.Query().Get("cursor")
			if len(c) <= 8192 {
				return c
			}
		}
	}
	return ""
}
func (a hfAPI) search(ctx context.Context, q, format, cursor string) (HFSearch, error) {
	out := HFSearch{Models: []HFModel{}}
	if len(q) > 256 || len(cursor) > 8192 || (format != "" && format != "all" && format != "gguf") {
		return out, errors.New("Некорректный запрос каталога")
	}
	params := url.Values{"limit": {hfPageSize}, "sort": {"downloads"}, "direction": {"-1"}, "expand": {"downloads", "likes", "pipeline_tag", "library_name", "gated", "private", "disabled", "tags"}}
	if q = strings.TrimSpace(q); q != "" {
		params.Set("search", q)
	}
	if format == "gguf" {
		params.Set("filter", "gguf")
	}
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	var models []hfMetadata
	h, e := a.get(ctx, hfOrigin+"/api/models?"+params.Encode(), &models)
	if e != nil {
		return out, e
	}
	for _, m := range models {
		if validHFRepo(m.repoID()) && !m.Private {
			v := m.summary()
			if format == "gguf" {
				v.GGUF = true
			}
			out.Models = append(out.Models, v)
		}
	}
	out.NextCursor = hfNext(h)
	return out, nil
}

type HFFile struct {
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	Quantization string `json:"quantization"`
	SHA          string `json:"sha256"`
	Compatible   bool   `json:"compatible"`
	Downloadable bool   `json:"downloadable"`
	Reason       string `json:"reason"`
	Estimate     int    `json:"estimated_mib"`
}
type HFRepo struct {
	HFModel
	Revision string   `json:"revision"`
	Files    []HFFile `json:"files"`
	Reason   string   `json:"reason"`
}

func hfWeightExt(file string) string {
	ext := strings.ToLower(path.Ext(file))
	switch ext {
	case ".gguf", ".safetensors", ".bin", ".pt", ".pth", ".onnx", ".mlmodel", ".mlpackage":
		return ext
	}
	return ""
}
func hfDownloadReason(m hfMetadata, f HFFile) string {
	if m.Private || m.gated() || m.Disabled {
		return "Требуется доступ/согласие Hugging Face; публичная загрузка недоступна"
	}
	if !validHFFile(f.Name) {
		return "Некорректное имя файла"
	}
	if hfWeightExt(f.Name) == "" {
		return "Загрузка разрешена только для файлов весов"
	}
	if f.Size < 16 || f.Size > hfMaxModelBytes || !hfDigest.MatchString(f.SHA) {
		return "Нет подтверждённого размера и SHA-256 файла"
	}
	return ""
}
func hfFileReason(m hfMetadata, f HFFile) string {
	if e := hfDownloadReason(m, f); e != "" {
		return e
	}
	if !strings.EqualFold(path.Ext(f.Name), ".gguf") {
		return "Формат не поддержан текущим локальным runtime"
	}
	lower := strings.ToLower(path.Base(f.Name))
	if hfSplit.MatchString(f.Name) {
		return "Модель разбита на несколько GGUF частей; импорт сейчас не поддержан"
	}
	if strings.Contains(lower, "mmproj") || strings.Contains(lower, "lora") || strings.Contains(lower, "adapter") {
		return "Дополнительные веса/адаптер, не самостоятельная модель"
	}
	switch m.Pipeline {
	case "", "text-generation", "text2text-generation", "image-text-to-text", "conversational":
	default:
		return "Тип модели не поддержан текущим текстовым runtime"
	}
	return ""
}
func (a hfAPI) repo(ctx context.Context, id, revision string) (HFRepo, error) {
	out := HFRepo{Files: []HFFile{}}
	if !validHFRepo(id) || (revision != "" && !hfCommit.MatchString(revision)) {
		return out, errors.New("Некорректный репозиторий или версия")
	}
	endpoint := hfOrigin + "/api/models/" + hfEscapePath(id)
	if revision != "" {
		endpoint += "/revision/" + revision
	}
	endpoint += "?blobs=true"
	var m hfMetadata
	if _, e := a.get(ctx, endpoint, &m); e != nil {
		return out, e
	}
	if !validHFRepo(m.repoID()) || !hfCommit.MatchString(m.SHA) || (revision != "" && m.SHA != revision) {
		return out, errors.New("Hugging Face не подтвердил точную версию")
	}
	out.HFModel = m.summary()
	out.Revision = m.SHA
	for _, s := range m.Siblings {
		// Skip READMEs and configs. Show alternative weight formats even though the runner cannot load them.
		ext := hfWeightExt(s.Name)
		if ext == "" {
			continue
		}
		f := HFFile{Name: s.Name, Size: s.Size, SHA: strings.ToLower(s.LFS.SHA)}
		if s.LFS.Size != 0 && s.LFS.Size != s.Size {
			f.SHA = ""
		}
		if ext == ".gguf" {
			f.Quantization = hfQuant(f.Name)
		} else {
			f.Quantization = strings.TrimPrefix(ext, ".")
		}
		f.Downloadable = hfDownloadReason(m, f) == ""
		f.Reason = hfFileReason(m, f)
		f.Compatible = f.Reason == ""
		if f.Compatible {
			f.Estimate = hfWeightEstimate(f.Size, 4096)
			f.Reason = "GGUF: текстовый режим; архитектура проверяется при запуске"
			if m.Pipeline == "image-text-to-text" {
				f.Reason += "; зрение не подключается"
			}
		}
		out.Files = append(out.Files, f)
	}
	sort.SliceStable(out.Files, func(i, j int) bool {
		a, b := out.Files[i], out.Files[j]
		if a.Compatible != b.Compatible {
			return a.Compatible
		}
		if a.Size != b.Size {
			return a.Size < b.Size
		}
		return a.Name < b.Name
	})
	if !out.GGUF {
		out.Reason = "Нет GGUF для текущего текстового движка. Поддержанные файлы весов можно сохранить без запуска."
	} else {
		out.Reason = "Совместимые варианты — кандидаты на запуск llama.cpp; запуск и качество не гарантируются."
	}
	if out.Gated || out.Private || out.Disabled {
		out.Reason = "Публичная загрузка недоступна без разрешения Hugging Face."
	}
	return out, nil
}
func hfWeightEstimate(size int64, ctx int) int {
	if size <= 0 || size > hfMaxModelBytes {
		return 0
	}
	return int((size+1048575)>>20) + (ctx+7)/8 + 896
}

// Only the confirmed commit and file metadata are persisted. Paths and URLs
// are regenerated; catalog input cannot point at a user file or third-party URL.
type hfPin struct {
	Repo     string `json:"repo"`
	Revision string `json:"revision"`
	File     string `json:"file"`
	Size     int64  `json:"size"`
	SHA      string `json:"sha256"`
	Pipeline string `json:"pipeline_tag"`
	Archive  bool   `json:"archive,omitempty"`
}

func hfID(p hfPin) string {
	h := sha256.Sum256([]byte(p.Repo + "\x00" + p.Revision + "\x00" + p.File))
	if p.Archive {
		return "hf-archive-" + hex.EncodeToString(h[:16])
	}
	return "hf-" + hex.EncodeToString(h[:16])
}
func (p hfPin) model(data string) (Model, error) {
	if !validHFRepo(p.Repo) || !hfCommit.MatchString(p.Revision) {
		return Model{}, errors.New("Некорректные данные репозитория")
	}
	meta := hfMetadata{Pipeline: p.Pipeline}
	f := HFFile{Name: p.File, Size: p.Size, SHA: p.SHA}
	if e := hfDownloadReason(meta, f); e != "" {
		return Model{}, errors.New(e)
	}
	if !p.Archive {
		if e := hfFileReason(meta, f); e != "" {
			return Model{}, errors.New(e)
		}
	}
	id := hfID(p)
	filename := id + hfWeightExt(p.File)
	dest := filepath.Join(data, "models", "hf", filename)
	variant := hfQuant(p.File)
	if hfWeightExt(p.File) != ".gguf" {
		variant = strings.TrimPrefix(hfWeightExt(p.File), ".")
	}
	m := Model{ID: id, Name: p.Repo + " · " + variant, Kind: "chat", Desc: "Публичный GGUF · " + p.File + " · " + p.Revision[:8], Caps: []string{"chat"}, AgentNote: "Запуск llama.cpp и способность к инструментам зависят от архитектуры и обучения модели.", Source: "Hugging Face · SHA-256", Path: dest, Size: p.Size, RAM: (hfWeightEstimate(p.Size, 4096) + 1023) / 1024, Remote: true, HFFile: p.File, HFRepo: p.Repo, HFRevision: p.Revision, StorageFile: "models/hf/" + filename, files: []asset{{URL: hfOrigin + "/" + hfEscapePath(p.Repo) + "/resolve/" + p.Revision + "/" + hfEscapePath(p.File), Name: path.Base(p.File), SHA: p.SHA, Size: p.Size, path: dest}}}
	if p.Archive {
		m.Kind = "archive"
		m.Desc = "Только хранение · " + p.File + " · " + p.Revision[:8]
		m.Caps = nil
		m.AgentNote = ""
		m.RAM = 0
	}
	return m, nil
}

type hfRegistry struct {
	mu     sync.RWMutex
	models map[string]Model
	api    *hfAPI
}

func (s *Studio) hfAPI() hfAPI {
	if s.hf.api != nil {
		return *s.hf.api
	}
	return publicHFAPI()
}
func (s *Studio) allModels() []Model {
	out := append([]Model{}, s.models...)
	s.hf.mu.RLock()
	defer s.hf.mu.RUnlock()
	for _, m := range s.hf.models {
		out = append(out, m)
	}
	start := len(s.models)
	sort.Slice(out[start:], func(i, j int) bool {
		a, b := out[start+i], out[start+j]
		if a.Name == b.Name {
			return a.ID < b.ID
		}
		return a.Name < b.Name
	})
	return out
}
func (s *Studio) findHF(id string) (Model, bool) {
	s.hf.mu.RLock()
	defer s.hf.mu.RUnlock()
	m, ok := s.hf.models[id]
	return m, ok
}
func hfPinDir(data string) string { return filepath.Join(data, "models", "hf") }
func (s *Studio) loadHFModels() {
	dir := hfPinDir(s.data)
	entries, e := os.ReadDir(dir)
	if e != nil {
		return
	}
	s.hf.mu.Lock()
	defer s.hf.mu.Unlock()
	s.hf.models = map[string]Model{}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(entry.Name(), "hf-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, e := entry.Info()
		if e != nil || !info.Mode().IsRegular() || info.Size() > 16<<10 {
			continue
		}
		b, e := os.ReadFile(filepath.Join(dir, entry.Name()))
		if e != nil {
			continue
		}
		var p hfPin
		if json.Unmarshal(b, &p) != nil {
			continue
		}
		m, e := p.model(s.data)
		if e != nil || entry.Name() != m.ID+".json" {
			continue
		}
		s.hf.models[m.ID] = m
	}
}
func (s *Studio) importHF(ctx context.Context, repo, rev, file string, archive ...bool) (Model, error) {
	storeOnly := len(archive) > 0 && archive[0]
	if !validHFRepo(repo) || !hfCommit.MatchString(rev) || !validHFFile(file) {
		return Model{}, errors.New("Выберите точный файл и версию репозитория")
	}
	metadata, e := s.hfAPI().repo(ctx, repo, rev)
	if e != nil {
		return Model{}, e
	}
	if metadata.ID != repo || metadata.Revision != rev {
		return Model{}, errors.New("Репозиторий или версия не совпадает с выбранными")
	}
	for _, f := range metadata.Files {
		if f.Name != file {
			continue
		}
		if !f.Downloadable || (!storeOnly && !f.Compatible) {
			return Model{}, errors.New(f.Reason)
		}
		p := hfPin{Repo: repo, Revision: rev, File: f.Name, Size: f.Size, SHA: f.SHA, Pipeline: metadata.Pipeline, Archive: storeOnly}
		m, e := p.model(s.data)
		if e != nil {
			return Model{}, e
		}
		s.hf.mu.Lock()
		defer s.hf.mu.Unlock()
		if prev, ok := s.hf.models[m.ID]; ok {
			if prev.Size != m.Size || prev.files[0].SHA != p.SHA {
				return Model{}, errors.New("Метаданные уже сохранённой версии отличаются")
			}
			return prev, nil
		}
		dir := hfPinDir(s.data)
		if e = os.MkdirAll(dir, 0700); e != nil {
			return Model{}, e
		}
		if st, e := os.Lstat(dir); e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return Model{}, errors.New("Недопустимая папка каталога")
		}
		b, e := json.Marshal(p)
		if e != nil {
			return Model{}, e
		}
		tmp, e := os.CreateTemp(dir, ".pin-")
		if e != nil {
			return Model{}, e
		}
		name := tmp.Name()
		defer os.Remove(name)
		_, e = tmp.Write(b)
		if e == nil {
			e = tmp.Sync()
		}
		ce := tmp.Close()
		if e == nil {
			e = ce
		}
		if e != nil {
			return Model{}, e
		}
		// Link installs new pin without ever overwriting an existing file.
		dst := filepath.Join(dir, m.ID+".json")
		if e = os.Link(name, dst); e != nil {
			return Model{}, errors.New("Не удалось сохранить запись; существующий файл не изменён")
		}
		if s.hf.models == nil {
			s.hf.models = map[string]Model{}
		}
		s.hf.models[m.ID] = m
		return m, nil
	}
	return Model{}, errors.New("Выбранный файл не найден в версии репозитория")
}
func (s *Studio) handleHFSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "GET only")
		return
	}
	q := r.URL.Query()
	if len(q.Get("q")) > 256 || len(q.Get("cursor")) > 8192 {
		fail(w, 400, "Некорректный запрос каталога")
		return
	}
	res, e := s.hfAPI().search(r.Context(), q.Get("q"), q.Get("format"), q.Get("cursor"))
	if e != nil {
		fail(w, 502, e.Error())
		return
	}
	writeJSON(w, 200, res)
}
func (s *Studio) handleHFRepo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "GET only")
		return
	}
	q := r.URL.Query()
	if !validHFRepo(q.Get("id")) {
		fail(w, 400, "Некорректный репозиторий")
		return
	}
	res, e := s.hfAPI().repo(r.Context(), q.Get("id"), "")
	if e != nil {
		fail(w, 502, e.Error())
		return
	}
	writeJSON(w, 200, res)
}
func (s *Studio) handleHFImport(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Repo     string `json:"repo"`
		Revision string `json:"revision"`
		File     string `json:"file"`
		Archive  bool   `json:"archive"`
	}
	if r.Method != http.MethodPost || decode(r, 4096, &q) != nil {
		fail(w, 400, "Некорректный запрос импорта")
		return
	}
	m, e := s.importHF(r.Context(), q.Repo, q.Revision, q.File, q.Archive)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	m.Remaining, m.Installed = m.remaining()
	if m.Installed && m.Kind == "archive" {
		m.Status = "stored"
	} else if m.Installed && modelFile(m.Path) {
		m.Status = "ready"
	} else {
		m.Status = "download"
	}
	m.Detail = "GGUF · точная версия и SHA-256"
	if m.Kind == "archive" {
		m.Detail = "Только хранение · точная версия и SHA-256; запуск недоступен"
	}
	writeJSON(w, 200, m)
}
