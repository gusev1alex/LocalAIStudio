package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"

	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed ui/*
var ui embed.FS

const AppVersion = "0.6.0"

type Model struct {
	HFFile      string   `json:"hf_file,omitempty"`
	HFRepo      string   `json:"hf_repo,omitempty"`
	HFRevision  string   `json:"hf_revision,omitempty"`
	StorageFile string   `json:"storage_file,omitempty"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Desc        string   `json:"desc"`
	Caps        []string `json:"caps,omitempty"`
	AgentNote   string   `json:"agent_note,omitempty"`
	Path        string   `json:"-"`
	files       []asset
	Remaining   int64  `json:"remaining"`
	Installed   bool   `json:"installed"`
	Source      string `json:"source"`

	Size     int64  `json:"size"`
	RAM      int    `json:"ram"`
	Status   string `json:"status"`
	Detail   string `json:"detail"`
	Remote   bool   `json:"downloadable"`
	Progress int64  `json:"progress"`
}
type Runtime struct {
	Model        string        `json:"model"`
	Port         int           `json:"port"`
	PID          int           `json:"pid"`
	Startup      int           `json:"startup_ms"`
	Key          string        `json:"-"`
	Cmd          *exec.Cmd     `json:"-"`
	Context      int           `json:"context"`
	Mapping      bool          `json:"mapping"`
	Quantization string        `json:"quantization"`
	Done         chan struct{} `json:"-"`
}
type Studio struct {
	hf             hfRegistry
	devices        map[string]string
	voice          voiceState
	agent          agentState
	computer       computerState
	updater        updaterState
	verified       sync.Map
	imagePython    string
	voiceBase      string
	cancelDownload context.CancelFunc
	lastUsed       time.Time

	home, data, worker, python, mediaPython, llama, token, addr string
	models                                                      []Model
	mu                                                          sync.Mutex
	active                                                      *Runtime
	gate                                                        chan struct{}
	downloads                                                   map[string]int64
	downloadErr                                                 map[string]string
	deps                                                        map[string]bool
	storageMu                                                   sync.Mutex
	db                                                          *DB
	policy                                                      Policy
	policyMu                                                    sync.Mutex
	memoryMu                                                    sync.Mutex
	swapBaseline                                                int
	swapObserved                                                bool
}
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
type Chat struct {
	Spoken    bool      `json:"spoken"`
	Model     string    `json:"model"`
	ChatID    string    `json:"chat_id"`
	Messages  []Message `json:"messages"`
	MaxTokens int       `json:"max_tokens"`
}

func secret() string {
	b := make([]byte, 24)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func exists(p string) bool { s, e := os.Stat(p); return e == nil && s.IsDir() }
func modelFile(p string) bool {
	f, e := os.Open(p)
	if e != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 4)
	_, e = io.ReadFull(f, b)
	return e == nil && string(b) == "GGUF"
}
func writeJSON(w http.ResponseWriter, n int, obj any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(n)
	json.NewEncoder(w).Encode(obj)
}
func fail(w http.ResponseWriter, n int, e string) { writeJSON(w, n, map[string]string{"error": e}) }
func decode(r *http.Request, n int64, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, n)).Decode(v)
}
func gib(b uint64) float64 { return float64(b) / (1 << 30) }
func lookPath(name string) string {
	p, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return p
}
func firstExecutable(paths ...string) string {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
func (s *Studio) catalog() []Model {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.allModels()
	for i := range out {
		m := &out[i]
		complete := true
		if len(m.files) > 0 {
			m.Remaining, complete = m.remaining()
			m.Installed = complete
		}
		if m.Kind == "archive" {
			m.Status = "download"
			m.Detail = "Только хранение; запуск недоступен"
			if complete {
				m.Status = "stored"
				m.Detail = "Локальные веса · только хранение"
			}
		} else if m.Kind == "chat" {
			if complete && modelFile(m.Path) {
				m.Status = "ready"
				m.Detail = "GGUF · локальные веса"
				if _, e := os.Stat(s.llama); e != nil {
					m.Status = "dependency"
					m.Detail = "Нужен llama-server"
				}
			} else {
				m.Status = "download"
				m.Detail = "Нет локальных весов"
			}
		} else {
			available := exists(m.Path)
			required := s.deps["torch"] && s.deps["diffusers"] && s.deps["PIL"] && s.deps["transformers"]
			if len(m.files) > 0 {
				available = complete
				required = required && s.deps["safetensors"] && s.deps["accelerate"]
			} else if m.Kind != "audio" {
				_, e := os.Stat(filepath.Join(m.Path, "model_index.json"))
				available = available && e == nil
			}
			if m.Kind == "video" {
				required = required && s.deps["imageio"] && s.deps["imageio_ffmpeg"]
			}
			if m.Kind == "audio" {
				required = s.deps["mlx_audio"] && s.deps["numpy"]
				matches, _ := filepath.Glob(filepath.Join(m.Path, "*.safetensors"))
				available = available && len(matches) > 0
				for _, p := range matches {
					if _, e := os.Stat(p); e != nil {
						available = false
					}
				}
			}
			if !available {
				m.Status = "weights"
				m.Detail = "Нужны локальные веса"
			}
			if !required {
				m.Status = "dependency"
				m.Detail = "Проверьте окружение Python и ускорение"
			}
			if available && required {
				m.Status = "ready"
				m.Detail = "Локальные веса · Python"
			}
		}
		if e := s.downloadErr[m.ID]; e != "" {
			m.Detail = e
		}
		if v, ok := s.downloads[m.ID]; ok {
			m.Progress = v
			m.Status = "downloading"
		}
		if s.active != nil && s.active.Model == m.ID && m.Status != "downloading" {
			m.Status = "running"
			m.Detail = "Model runtime загружен"
		}
		m.Remote = len(m.files) > 0
	}
	return out
}
func (s *Studio) find(id string) (Model, error) {
	for _, m := range s.models {
		if m.ID == id {
			return m, nil
		}
	}
	if m, ok := s.findHF(id); ok {
		return m, nil
	}
	return Model{}, errors.New("Модель не найдена")
}
func (s *Studio) stopModel() {
	s.mu.Lock()
	a := s.active
	s.active = nil
	s.mu.Unlock()
	if a != nil {
		terminateProcess(a.Cmd, a.Done)
	}
}
func (s *Studio) stop() {
	s.stopSpeech()
	s.stopModel()
	s.memoryMu.Lock()
	s.swapObserved = false
	s.memoryMu.Unlock()
}
func (s *Studio) start(ctx context.Context, m Model) (*Runtime, bool, error) {
	s.mu.Lock()
	a := s.active
	s.mu.Unlock()
	mp := s.modelPolicy(m)
	if a != nil && a.Model == m.ID && a.Context == mp.Context && a.Mapping && a.Quantization == mp.Quantization {
		select {
		case <-a.Done:
			s.stopModel()
		default:
			return a, false, nil
		}
	}
	s.stopModel()
	if _, ok := m.remaining(); !ok || !modelFile(m.Path) {
		return nil, false, errors.New("Сначала скачайте GGUF")
	}
	effective, e := s.effectiveModel(m, mp)
	if e != nil {
		return nil, false, e
	}
	key := secret()
	cmd := exec.Command(s.python, s.worker, "serve", "--model", effective.Path, "--llama", s.llama, "--key", key, "--context", strconv.Itoa(mp.Context), "--mapping", "true")
	device, layers := s.chatDevice(effective)
	cmd.Args = append(cmd.Args, "--device", device, "--layers", layers)
	log, _ := os.OpenFile(filepath.Join(s.data, "runtime.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if log != nil {
		defer log.Close()
		cmd.Stderr = log
	}
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		return nil, false, e
	}
	if e = cmd.Start(); e != nil {
		return nil, false, e
	}
	a = &Runtime{Model: m.ID, Context: mp.Context, Mapping: true, Quantization: mp.Quantization, Key: key, Cmd: cmd, Done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			ready <- json.Unmarshal(sc.Bytes(), a)
		} else {
			ready <- errors.New("Не удалось запустить Python runtime (runtime.log)")
		}
		for sc.Scan() {
		}
		_ = cmd.Wait()
		close(a.Done)
	}()
	select {
	case e := <-ready:
		if e != nil || a.Port == 0 {
			terminateProcess(cmd, a.Done)
			if e == nil {
				e = errors.New("Runtime не предоставил порт")
			}
			return nil, false, e
		}
	case <-ctx.Done():
		terminateProcess(cmd, a.Done)
		return nil, false, ctx.Err()
	case <-time.After(125 * time.Second):
		terminateProcess(cmd, a.Done)
		return nil, false, errors.New("Истекло время запуска")
	}
	s.mu.Lock()
	s.active = a
	s.lastUsed = time.Now()
	s.mu.Unlock()
	if reason := s.memoryReason(s.getPolicy(), s.residentRSS(), true); reason != "" {
		s.stop()
		return nil, false, errors.New(reason)
	}
	return a, true, nil
}
func (s *Studio) lock(w http.ResponseWriter) bool {
	select {
	case s.gate <- struct{}{}:
		return true
	default:
		fail(w, 409, "Другая локальная задача уже выполняется")
		return false
	}
}
func (s *Studio) unlock() { <-s.gate }
func stream(w http.ResponseWriter, obj any) {
	b, _ := json.Marshal(obj)
	fmt.Fprintf(w, "data: %s\n\n", b)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
func (s *Studio) chat(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "POST only")
		return
	}
	var q Chat
	if decode(r, 1<<20, &q) != nil || len(q.Messages) == 0 || len(q.Messages) > 1000 {
		fail(w, 400, "Некорректный диалог")
		return
	}
	for _, m := range q.Messages {
		if (m.Role != "user" && m.Role != "assistant" && m.Role != "system") || len(m.Content) > 32000 {
			fail(w, 400, "Недопустимое сообщение")
			return
		}
	}
	m, e := s.find(q.Model)
	if e != nil || m.Kind != "chat" {
		fail(w, 400, "Выберите текстовую модель")
		return
	}
	if !s.lock(w) {
		return
	}
	defer s.unlock()
	defer func() { s.mu.Lock(); s.lastUsed = time.Now(); s.mu.Unlock() }()
	if q.MaxTokens < 1 || q.MaxTokens > 1024 {
		q.MaxTokens = 512
	}
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	warmRSS := float64(0)
	if e := s.checkPack(r.Context(), m); e != nil {
		fail(w, 409, e.Error())
		return
	}
	if active != nil && active.Model != m.ID {
		if _, ok := m.remaining(); !ok || !modelFile(m.Path) {
			fail(w, 409, "Сначала добавьте модель")
			return
		}
		s.stopModel()
	}
	if active != nil && active.Model == m.ID {
		warmRSS = runtimeRSS(active.PID)
	}
	mp, limit, estimated, e := s.budget(m, warmRSS)
	if e != nil && s.speechPID() > 0 {
		s.stopSpeech()
		time.Sleep(120 * time.Millisecond)
		mp, limit, estimated, e = s.budget(m, warmRSS)
	}
	if e != nil {
		fail(w, 409, e.Error())
		return
	}
	original := q.Messages
	var trimmed int
	pref, prefErr := s.preferences()
	if prefErr != nil {
		fail(w, 500, "Проверьте voice.json")
		return
	}
	id := pref.ChatPrompt
	if q.Spoken {
		id = pref.VoicePrompt
	}
	var system []Message
	if instruction := lookup(pref.Prompts, id); instruction != nil {
		system = []Message{{"system", instruction.Text}}
	}
	q.Messages, trimmed, e = trimContext(q.Messages, mp.Context-tokenEstimate(system)+12, q.MaxTokens)
	if len(system) > 0 {
		q.Messages = append(system, q.Messages...)
	}
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	sources := []RecallSource{}
	recallQuery, explicitRecall := recallIntent(q.Messages[len(q.Messages)-1].Content)
	if explicitRecall && q.Messages[len(q.Messages)-1].Role == "user" {
		room := mp.Context - q.MaxTokens - 64 - tokenEstimate(q.Messages)
		s.storageMu.Lock()
		var excerpt string
		sources, excerpt, e = s.db.recall(recallQuery, q.ChatID, room)
		s.storageMu.Unlock()
		if e != nil {
			fail(w, 500, "Локальный поиск: "+e.Error())
			return
		}
		if excerpt == "" && len(sources) == 0 {
			note := "\n[Локальный поиск: подходящий чат не найден. Не выдумывай прошлый разговор.]"
			if tokenEstimate([]Message{{"user", note}}) < room {
				excerpt = note
			}
		}
		if excerpt != "" {
			q.Messages = append([]Message(nil), q.Messages...)
			q.Messages[len(q.Messages)-1].Content += excerpt
		}
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	t0 := time.Now()
	if explicitRecall {
		stream(w, map[string]any{"type": "recall", "sources": sources, "query": recallQuery})
	}
	stream(w, map[string]any{"type": "context", "estimated_tokens": tokenEstimate(q.Messages), "original_tokens": tokenEstimate(original), "trimmed": trimmed, "context_limit": mp.Context, "estimate_mib": estimated, "limit_mib": limit})
	stream(w, map[string]any{"type": "status", "status": "Загрузка модели…"})
	a, cold, e := s.start(r.Context(), m)
	if e != nil {
		stream(w, map[string]any{"type": "error", "error": e.Error()})
		return
	}
	stream(w, map[string]any{"type": "status", "status": "Генерация локально", "cold": cold})
	payload := map[string]any{"model": "local", "messages": q.Messages, "stream": true, "stream_options": map[string]bool{"include_usage": true}, "max_tokens": q.MaxTokens, "temperature": 0.6, "cache_prompt": true}
	if q.Spoken {
		payload["temperature"] = 0.3
	}
	b, _ := json.Marshal(payload)
	genctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	type monitorResult struct {
		peak   float64
		reason string
	}
	monitorDone := make(chan monitorResult, 1)
	haltMonitor := make(chan struct{})
	go func() {
		peak := runtimeRSS(a.PID)
		reason := ""
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		ticks := 0
		for {
			select {
			case <-haltMonitor:
				monitorDone <- monitorResult{peak, reason}
				return
			case <-ticker.C:
				ticks++
				rss := runtimeRSS(a.PID)
				if rss > peak {
					peak = rss
				}
				reason = s.memoryReason(s.getPolicy(), s.residentRSS(), ticks%3 == 0)
				if reason != "" {
					cancel()
					monitorDone <- monitorResult{peak, reason}
					return
				}
			}
		}
	}()
	var mon monitorResult
	monEnded := false
	finishMonitor := func() monitorResult {
		if !monEnded {
			close(haltMonitor)
			mon = <-monitorDone
			monEnded = true
		}
		return mon
	}
	defer func() {
		v := finishMonitor()
		if v.reason != "" || r.Context().Err() != nil {
			s.stop()
		}
	}()
	req, _ := http.NewRequestWithContext(genctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", a.Port), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.Key)
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		if r.Context().Err() == nil {
			v := finishMonitor()
			msg := e.Error()
			if v.reason != "" {
				msg = v.reason
			}
			stream(w, map[string]any{"type": "error", "error": msg})
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		stream(w, map[string]any{"type": "error", "error": "Runtime: " + string(data)})
		return
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 16384), 1<<20)
	ttft := int64(0)
	count := 0
	promptCount := 0
	rate := float64(0)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		raw := strings.TrimPrefix(line, "data: ")
		if raw == "[DONE]" {
			break
		}
		var v struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage struct {
				Completion int `json:"completion_tokens"`
				Prompt     int `json:"prompt_tokens"`
			} `json:"usage"`
			Timings struct {
				Predicted int     `json:"predicted_n"`
				Rate      float64 `json:"predicted_per_second"`
			} `json:"timings"`
		}
		if json.Unmarshal([]byte(raw), &v) != nil {
			continue
		}
		if v.Usage.Prompt > 0 {
			promptCount = v.Usage.Prompt
		}
		if v.Usage.Completion > 0 {
			count = v.Usage.Completion
		}
		if v.Timings.Predicted > 0 {
			count = v.Timings.Predicted
		}
		if v.Timings.Rate > 0 {
			rate = v.Timings.Rate
		}
		for _, ch := range v.Choices {
			if ch.Delta.Content != "" {
				if ttft == 0 {
					ttft = time.Since(t0).Milliseconds()
				}
				stream(w, map[string]any{"type": "delta", "text": ch.Delta.Content})
			}
		}
	}
	if r.Context().Err() != nil {
		return
	}
	if sc.Err() != nil {
		v := finishMonitor()
		msg := sc.Err().Error()
		if v.reason != "" {
			s.stop()
			msg = v.reason
		}
		stream(w, map[string]any{"type": "error", "error": msg})
		return
	}
	total := time.Since(t0).Milliseconds()
	if rate == 0 && count > 0 && total > ttft {
		rate = float64(count) * 1000 / float64(total-ttft)
	}
	rss := runtimeRSS(a.PID)
	sample := finishMonitor()
	peak := int(max(sample.peak, rss) + 0.999)
	if sample.reason == "" {
		sample.reason = s.memoryReason(s.getPolicy(), s.residentRSS(), true)
	}
	if sample.reason != "" {
		s.stop()
		stream(w, map[string]any{"type": "error", "error": sample.reason})
		return
	}
	s.storageMu.Lock()
	_, _ = s.db.query("INSERT INTO telemetry VALUES(?,?,?,?,?,?,?,?,?,?)", time.Now().Unix(), m.ID, promptCount, count, ttft, total, peak, estimated, trimmed, len(q.Messages))
	s.storageMu.Unlock()
	stream(w, map[string]any{"peak_rss_mib": peak, "prompt_tokens": promptCount, "estimated_tokens": tokenEstimate(q.Messages), "estimated_mib": estimated, "limit_mib": limit, "trimmed": trimmed, "context_limit": mp.Context, "type": "done", "ttft_ms": ttft, "total_ms": total, "tokens": count, "tokens_per_second": rate, "cold": cold, "startup_ms": a.Startup, "rss_mib": rss})
}
func (s *Studio) generate(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "POST only")
		return
	}
	if !parseLocalMultipart(w, r, s.data) {
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	id, prompt := r.FormValue("model"), strings.TrimSpace(r.FormValue("prompt"))
	if prompt == "" || len(prompt) > 8000 {
		fail(w, 400, "Введите текст")
		return
	}
	m, e := s.find(id)
	if e != nil || (m.Kind != "photo" && m.Kind != "video" && m.Kind != "audio") {
		fail(w, 400, "Выберите медиамодель")
		return
	}
	ready := false
	for _, x := range s.catalog() {
		if x.ID == id && x.Status == "ready" {
			ready = true
		}
	}
	if disk(s.data) < (1 << 30) {
		fail(w, 409, "Для записи результата оставьте 1 ГиБ")
		return
	}
	if !ready {
		fail(w, 409, "Сначала добавьте модель и Python-зависимости")
		return
	}
	if !s.lock(w) {
		return
	}
	defer s.unlock()
	s.stop()
	if e := s.checkPack(r.Context(), m); e != nil {
		fail(w, 409, e.Error())
		return
	}
	_, mediaLimit, mediaEstimate, e := s.budget(m, 0)
	var settings MediaSettings
	if m.Kind == "photo" || m.Kind == "video" {
		settings = mediaFromForm(r, m)
		if e = settings.validate(m); e != nil {
			fail(w, 400, e.Error())
			return
		}
		mediaEstimate = settings.estimate(m, s.deps["mps"] || s.deps["torch_cuda"])
		if mediaEstimate > mediaLimit || mediaEstimate > s.availableMiB(s.getPolicy()) {
			fail(w, 409, fmt.Sprintf("Оценка %d МиБ выше доступной памяти/общего бюджета %d МиБ", mediaEstimate, mediaLimit))
			return
		}
		if reason := s.memoryReason(s.getPolicy(), 0, true); reason != "" {
			fail(w, 409, reason)
			return
		}
	} else if e != nil {
		fail(w, 409, e.Error())
		return
	}
	var ext, ref string
	switch m.Kind {
	case "photo":
		ext = "png"
	case "video":
		ext = "mp4"
	case "audio":
		ext = "wav"
		if r.FormValue("consent") != "yes" {
			fail(w, 400, "Подтвердите разрешение владельца голоса")
			return
		}
		file, _, e := r.FormFile("reference")
		if e != nil {
			fail(w, 400, "Добавьте WAV")
			return
		}
		defer file.Close()
		if !wavReaderOK(file) {
			fail(w, 400, "Нужен непустой PCM16 WAV")
			return
		}
		if _, e = file.Seek(0, io.SeekStart); e != nil {
			fail(w, 400, "Не удалось прочитать WAV")
			return
		}
		tmp, e := os.CreateTemp(s.data, "ref-*.wav")
		if e != nil {
			fail(w, 500, "Не удалось открыть референс")
			return
		}
		ref = tmp.Name()
		defer os.Remove(ref)
		_, e = io.Copy(tmp, file)
		tmp.Close()
		if e != nil {
			fail(w, 400, "Не удалось прочитать WAV")
			return
		}
	}
	name := secret() + "." + ext
	out := filepath.Join(s.data, "outputs", name)
	args := []string{s.worker, "generate", "--kind", m.Kind, "--model", m.Path, "--prompt", prompt, "--output", out}
	if ref != "" {
		args = append(args, "--reference", ref, "--consent", "--quant-bits", strconv.Itoa(voxBits(s.modelPolicy(m).Quantization)))
	} else {
		args = append(args, "--width", strconv.Itoa(settings.Width), "--height", strconv.Itoa(settings.Height), "--output-width", strconv.Itoa(settings.OutputWidth), "--output-height", strconv.Itoa(settings.OutputHeight), "--steps", strconv.Itoa(settings.Steps), "--upscaler", settings.Upscaler)
	}
	t := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Minute)
	defer cancel()
	py := s.mediaPython
	if m.Kind != "audio" {
		py = s.imagePython
	}
	if m.ID == "motion" {
		base, _ := s.find("sd15")
		args = append(args, "--base", base.Path)
	}
	if m.ID == "sd15" {
		args = append(args, "--fp16")
	}
	cmd := exec.CommandContext(ctx, py, args...)
	log, _ := os.OpenFile(filepath.Join(s.data, "media.log"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if log != nil {
		defer log.Close()
		cmd.Stderr = log
		cmd.Stdout = log
	}
	if e := cmd.Start(); e != nil {
		os.Remove(out)
		fail(w, 500, "Не удалось запустить локальный Python")
		return
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	peak := float64(0)
	ticks := 0
	reason := ""
	var runErr error
loop:
	for {
		select {
		case runErr = <-wait:
			break loop
		case <-ticker.C:
			ticks++
			rss := runtimeRSS(cmd.Process.Pid)
			peak = max(peak, rss)
			reason = s.memoryReason(s.getPolicy(), rss, ticks%3 == 0)
			if reason != "" {
				cancel()
				runErr = <-wait
				break loop
			}
		}
	}
	if reason == "" {
		reason = s.memoryReason(s.getPolicy(), peak, true)
	}
	if runErr != nil || reason != "" {
		os.Remove(out)
		if reason == "" {
			reason = "Локальная генерация завершилась ошибкой; см. media.log"
		}
		fail(w, 500, reason)
		return
	}
	elapsed := time.Since(t).Milliseconds()
	s.storageMu.Lock()
	_, _ = s.db.query("INSERT INTO telemetry VALUES(?,?,?,?,?,?,?,?,?,?)", time.Now().Unix(), m.ID, 0, 0, 0, elapsed, int(peak), mediaEstimate, 0, 0)
	s.storageMu.Unlock()
	result := map[string]any{"url": "/output/" + name, "ms": elapsed, "kind": m.Kind, "peak_rss_mib": int(peak), "estimated_mib": mediaEstimate, "limit_mib": mediaLimit}
	if m.Kind != "audio" {
		result["width"] = settings.OutputWidth
		result["height"] = settings.OutputHeight
		result["upscaler"] = mediaUpscalerUsed(filepath.Join(s.data, "media.log"))
	}
	writeJSON(w, 200, result)

}
func (s *Studio) auth(w http.ResponseWriter, r *http.Request) bool {
	if r.Host != s.addr {
		fail(w, 403, "Host not allowed")
		return false
	}
	if r.URL.Path == "/" && r.URL.Query().Get("token") == s.token {
		http.SetCookie(w, &http.Cookie{Name: "localai", Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return false
	}
	c, e := r.Cookie("localai")
	if e != nil || c.Value != s.token {
		fail(w, 401, "Launch Local AI Studio to connect")
		return false
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		if r.Header.Get("X-LocalAI") != "1" {
			fail(w, 403, "Local request required")
			return false
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+s.addr {
			fail(w, 403, "Origin not allowed")
			return false
		}
	}
	return true
}
func (s *Studio) handler() http.Handler {
	root, _ := fs.Sub(ui, "ui")
	static := http.FileServer(http.FS(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' blob: data:; media-src 'self' blob:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		if !s.auth(w, r) {
			return
		}
		switch r.URL.Path {
		case "/api/device":
			memBytes := uint64(physicalMiB()) << 20
			s.mu.Lock()
			var active *Runtime = s.active
			s.mu.Unlock()
			_, llamaOK := os.Stat(s.llama)
			if llamaOK != nil {
				_, llamaOK = exec.LookPath(s.llama)
			}
			writeJSON(w, 200, map[string]any{
				"version":      AppVersion,
				"chip":         chipName(),
				"arch":         runtime.GOARCH,
				"ram_gib":      gib(memBytes),
				"disk_gib":     gib(disk(s.data)),
				"os":           runtime.GOOS,
				"data_dir":     s.data,
				"accelerator":  acceleratorLabel(s.deps),
				"backends":     supportedBackends(s.deps),
				"llama_ready":  llamaOK == nil,
				"active":       active,
				"dependencies": s.deps,
			})
		case "/api/onboarding":
			s.handleOnboarding(w, r)
		case "/api/knowledge":
			s.handleKnowledge(w, r)
		case "/api/agent/runs":
			s.handleAgentRuns(w, r)
		case "/api/agent/start":
			s.handleAgentStart(w, r)
		case "/api/agent/approve":
			s.handleAgentApprove(w, r)
		case "/api/agent/stop":
			s.handleAgentStop(w, r)
		case "/api/agent/resume":
			s.handleAgentResume(w, r)
		case "/api/computer/state":
			s.handleComputerState(w, r)
		case "/api/computer/windows":
			s.handleComputerWindows(w, r)
		case "/api/computer/preview":
			s.handleComputerPreview(w, r)
		case "/api/updater":
			s.handleUpdater(w, r)
		case "/api/hf/search":
			s.handleHFSearch(w, r)
		case "/api/hf/repo":
			s.handleHFRepo(w, r)
		case "/api/hf/import":
			s.handleHFImport(w, r)
		case "/api/models":
			writeJSON(w, 200, s.catalog())
		case "/api/voice/presets":
			s.presets(w, r)
		case "/api/voice/turn":
			s.voiceTurn(w, r)
		case "/api/voice/frame":
			s.voiceFrame(w, r)
		case "/api/chat":
			s.chat(w, r)
		case "/api/download":
			s.download(w, r)
		case "/api/quantize":
			s.handleQuantize(w, r)
		case "/api/media/estimate":
			s.mediaEstimateHandler(w, r)
		case "/api/generate":
			s.generate(w, r)
		case "/api/unload":
			if r.Method != "POST" {
				fail(w, 405, "POST only")
				return
			}
			if !s.lock(w) {
				return
			}
			defer s.unlock()
			s.stop()
			writeJSON(w, 200, map[string]bool{"ok": true})
		case "/api/resources":
			writeJSON(w, 200, s.resourceState())
		case "/api/policy":
			if r.Method == "POST" {
				var p Policy
				if decode(r, 32<<10, &p) != nil {
					fail(w, 400, "Некорректная политика")
					return
				}
				if !s.lock(w) {
					return
				}
				defer s.unlock()
				for _, m := range s.allModels() {
					if mp, ok := p.Models[m.ID]; ok {
						if _, e := s.effectiveModel(m, mp); e != nil {
							fail(w, 400, e.Error())
							return
						}
					}
				}
				if e := s.setPolicy(p); e != nil {
					fail(w, 400, e.Error())
					return
				}
				s.stop()
				writeJSON(w, 200, p)
			} else {
				writeJSON(w, 200, s.getPolicy())
			}
		case "/api/telemetry":
			s.storageMu.Lock()
			defer s.storageMu.Unlock()
			rows, e := s.db.query("SELECT model,COUNT(*) AS requests,ROUND(AVG(prompt_tokens),1) AS avg_prompt,ROUND(AVG(completion_tokens),1) AS avg_response,ROUND(AVG(ttft_ms),1) AS avg_ttft_ms,MAX(peak_rss_mib) AS peak_rss_mib,ROUND(AVG(estimated_mib),1) AS estimated_mib FROM telemetry GROUP BY model")
			if e != nil {
				fail(w, 500, e.Error())
				return
			}
			writeJSON(w, 200, rows)
		case "/api/history":
			s.storageMu.Lock()
			defer s.storageMu.Unlock()
			if r.Method == "POST" {
				var c StoredChat
				if decode(r, 8<<20, &c) != nil {
					fail(w, 400, "Некорректная история")
					return
				}
				if e := s.db.save(c, true); e != nil {
					fail(w, 500, e.Error())
					return
				}
				writeJSON(w, 200, map[string]bool{"ok": true})
			} else {
				if e := s.db.resetIdle(s.getPolicy().IdleHours); e != nil {
					fail(w, 500, e.Error())
					return
				}
				rows, e := s.db.list(r.URL.Query().Get("q"))
				if e != nil {
					fail(w, 500, e.Error())
					return
				}
				writeJSON(w, 200, rows)
			}
		case "/api/history/detail":
			s.storageMu.Lock()
			defer s.storageMu.Unlock()
			if e := s.db.resetIdle(s.getPolicy().IdleHours); e != nil {
				fail(w, 500, e.Error())
				return
			}
			c, e := s.db.detail(r.URL.Query().Get("id"))
			if e != nil {
				fail(w, 404, e.Error())
				return
			}
			writeJSON(w, 200, c)

		default:
			if strings.HasPrefix(r.URL.Path, "/output/") {
				name := strings.TrimPrefix(r.URL.Path, "/output/")
				if filepath.Base(name) != name || len(name) > 60 {
					fail(w, 400, "Invalid file")
					return
				}
				http.ServeFile(w, r, filepath.Join(s.data, "outputs", name))
				return
			}
			static.ServeHTTP(w, r)
		}
	})
}
func (s *Studio) offload(now time.Time) {
	select {
	case s.gate <- struct{}{}:
		defer s.unlock()
	default:
		return
	}
	idleLimit := time.Duration(s.getPolicy().IdleMinutes) * time.Minute
	s.offloadSpeech(now, min(3*time.Minute, idleLimit))
	s.mu.Lock()
	a, last := s.active, s.lastUsed
	s.mu.Unlock()
	if a == nil {
		return
	}
	select {
	case <-a.Done:
		s.stop()
		return
	default:
	}
	if now.Sub(last) >= idleLimit || s.memoryReason(s.getPolicy(), s.residentRSS(), true) != "" {
		s.stop()
	}
}
func main() {
	if len(os.Args) == 2 && os.Args[1] == "--studio-update" {
		if runHelper() != nil {
			os.Exit(1)
		}
		return
	}
	os.Setenv("PYTHONDONTWRITEBYTECODE", "1")
	os.Setenv("HF_HUB_OFFLINE", "1")
	os.Setenv("HF_HUB_DISABLE_TELEMETRY", "1")
	data := flag.String("data", "", "data directory")
	worker := flag.String("worker", "", "Python worker")
	owner := flag.Int("owner-pid", 0, "owning desktop process")
	flag.Parse()
	home, _ := os.UserHomeDir()
	if *data == "" {
		*data = defaultDataDir(home)
	}
	if *worker == "" {
		*worker = "../python/worker.py"
	}
	for _, p := range []string{*data, filepath.Join(*data, "models"), filepath.Join(*data, "outputs"), filepath.Join(*data, "agent_runs"), filepath.Join(*data, "workspaces", "default")} {
		if e := os.MkdirAll(p, 0700); e != nil {
			panic(e)
		}
	}
	py, media, imagePy, llamaBin, base := discoverRuntimePaths(home, *data, *worker)
	voiceModels := filepath.Join(base, "models")
	if !exists(voiceModels) {
		voiceModels = filepath.Join(*data, "models")
	}
	os.Setenv("LOCALAI_VOICE_MODELS", voiceModels)
	s := &Studio{devices: detectLocal(py, llamaBin), home: home, data: *data, worker: *worker, python: py, mediaPython: media, imagePython: imagePy, voiceBase: base, llama: llamaBin, token: secret(), gate: make(chan struct{}, 1), downloads: map[string]int64{}, downloadErr: map[string]string{}, deps: map[string]bool{}}
	if media != "" {
		if b, e := exec.Command(media, *worker, "probe").Output(); e == nil {
			json.Unmarshal(b, &s.deps)
		}
	}
	for _, k := range []string{"torch", "diffusers", "PIL", "transformers", "imageio", "imageio_ffmpeg", "mps", "torch_cuda", "safetensors", "accelerate"} {
		delete(s.deps, k)
	}
	if s.imagePython != "" {
		if b, e := exec.Command(s.imagePython, *worker, "probe", "--visual").Output(); e == nil {
			json.Unmarshal(b, &s.deps)
		}
	}
	for _, id := range []string{"cuda", "metal", "rocm", "vulkan"} {
		s.deps["llama_"+id] = s.devices[id] != ""
	}
	modeldir := filepath.Join(*data, "models")
	f4 := filepath.Join(voiceModels, "qwen_4B.gguf")
	if !modelFile(f4) {
		f4 = filepath.Join(modeldir, "qwen_4B.gguf")
	}
	f2 := filepath.Join(voiceModels, "qwen_2B.gguf")
	if !modelFile(f2) {
		f2 = filepath.Join(modeldir, "qwen_2B.gguf")
	}

	vox := filepath.Join(home, ".cache", "huggingface", "hub", "models--mlx-community--VoxCPM2-bf16", "snapshots")
	snapshots, _ := filepath.Glob(filepath.Join(vox, "*"))
	if len(snapshots) > 0 {
		vox = snapshots[len(snapshots)-1]
	} else {
		vox = filepath.Join(modeldir, "VoxCPM2-bf16")
	}
	localSrc := "Локальные веса"
	if runtime.GOOS == "darwin" {
		localSrc = "Локальные веса на Mac"
	}
	s.models = []Model{
		{ID: "qwen2", Name: "Qwen 3.5 · 2B", Kind: "chat", Caps: []string{"chat", "tools-lite"}, AgentNote: "Компактная 2B модель: подходит для коротких задач (3–6 шагов), но ограничена в длинном планировании.", Desc: "Быстрые вопросы, малый расход памяти", Path: f2, Source: localSrc, Size: 1396198496, RAM: 4},
		{ID: "qwen4", Name: "Qwen 3.5 · 4B", Kind: "chat", Caps: []string{"chat", "tools-lite"}, AgentNote: "Компактная 4B модель: базовый вызов инструментов, ограниченная глубина многошагового плана.", Desc: "Больше контекста и качества ответа", Path: f4, Source: localSrc, Size: 3013027808, RAM: 7},
		{ID: "qwen08", Name: "Qwen 3.5 · 0.8B", Kind: "chat", Caps: []string{"chat"}, AgentNote: "Сверхкомпактная 0.8B модель: только простые одношаговые команды, не рекомендуется для сложного агента.", Desc: "Компактная модель для быстрых задач", Path: filepath.Join(modeldir, "Qwen3.5-0.8B-Q4_K_M.gguf"), Source: "axteam · Hugging Face", RAM: 3},
		{ID: "qwen7coder", Name: "Qwen 2.5 Coder · 7B", Kind: "chat", Caps: []string{"chat", "tools", "agent", "code"}, Desc: "Рекомендуется для режима Агент: надёжный JSON Tool Calling, Java/Go/Python код и сборка", Path: filepath.Join(modeldir, "qwen2.5-coder-7b-instruct-q4_k_m.gguf"), Source: "Qwen · Hugging Face (Q4_K_M)", RAM: 8},
		{ID: "qwen7vl", Name: "Qwen 2.5 VL · 7B", Kind: "chat", Caps: []string{"chat", "tools", "agent", "vision"}, Desc: "Мультимодальная модель (GGUF + mmproj) для Computer Use и анализа снимков окон", Path: filepath.Join(modeldir, "Qwen2.5-VL-7B-Instruct-Q4_K_M.gguf"), Source: "ggml-org · Hugging Face (Q4_K_M + Q8 mmproj)", RAM: 9},
		{ID: "sd15", Name: "Stable Diffusion 1.5", Kind: "photo", Desc: "512 × 512 · FP16 · OpenRAIL-M", Source: "SD 1.5 · Diffusers", RAM: 8},
		{ID: "motion", Name: "AnimateDiff Lightning", Kind: "video", Desc: "8 кадров · общая база SD 1.5", Source: "ByteDance · 4 шага", RAM: 10},
		{ID: "vox", Name: "VoxCPM2", Kind: "audio", Desc: "Синтез речи по разрешённому референсу (только macOS MLX)", Path: vox, Source: "MLX Audio (macOS Apple Silicon)", Size: 4980000000, RAM: 10},
	}
	for _, legacy := range []Model{
		{ID: "sd", Name: "Stable Diffusion 1.4", Kind: "photo", Path: filepath.Join(modeldir, "stable-diffusion-v1-4"), RAM: 8, Source: "Ваша папка"},
		{ID: "ltx", Name: "LTX Video", Kind: "video", Path: filepath.Join(modeldir, "ltx-video"), RAM: 16, Source: "Ваша папка"},
	} {
		if exists(legacy.Path) {
			s.models = append(s.models, legacy)
		}
	}
	s.setupPacks(modeldir)
	s.loadHFModels()
	s.loadPolicy()
	var dbErr error
	s.db, dbErr = openStore(*data)
	if dbErr != nil {
		panic(dbErr)
	}
	defer s.db.close()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		panic(e)
	}
	s.addr = l.Addr().String()
	life, dispose := context.WithCancel(context.Background())
	defer dispose()
	if *owner > 0 {
		closeSession := s.startUpdates(life, *owner)
		defer closeSession()
	}
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return life }}
	urlstr := url.URL{Scheme: "http", Host: s.addr, Path: "/", RawQuery: "token=" + s.token}
	fmt.Println(urlstr.String())
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for now := range ticker.C {
			s.offload(now)
		}
	}()
	if *owner > 0 {
		go func() {
			for {
				time.Sleep(2 * time.Second)
				if !processAlive(*owner) {
					s.stop()
					dispose()
					srv.Close()
					return
				}
			}
		}()
	}
	go func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		<-ch
		s.stop()
		dispose()
		srv.Close()
	}()
	if e = srv.Serve(l); e != nil && e != http.ErrServerClosed {
		panic(e)
	}
	s.stop()
}
