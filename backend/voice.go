package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Only server-created IDs may address audio on disk.
type preset struct{ ID, Name, Text string }
type preferences struct {
	Voices, Prompts                                         []preset
	Voice, ChatPrompt, VoicePrompt, Device, Language, Model string
	Threshold                                               float64
	Silence, Maximum                                        int
	SingleTurn                                              bool
}
type speechRuntime struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Scanner
	done chan struct{}
	used time.Time
}
type voiceState struct {
	mu       sync.Mutex
	id       string
	frames   chan []byte
	cancel   context.CancelFunc
	speechMu sync.Mutex
	speech   *speechRuntime
}

func (s *Studio) preferences() (preferences, error) {
	p := preferences{Voices: []preset{}, Prompts: []preset{{"short", "Собеседник", "Отвечай естественно и кратко на языке собеседника. Одна-две фразы без разметки и списков."}}, VoicePrompt: "short", Threshold: .56, Silence: 640, Maximum: 18, Language: "ru", Model: "qwen2"}
	b, e := os.ReadFile(filepath.Join(s.data, "voice.json"))
	if errors.Is(e, os.ErrNotExist) {
		return p, nil
	}
	if e != nil {
		return p, e
	}
	e = json.Unmarshal(b, &p)
	if p.Voices == nil {
		p.Voices = []preset{}
	}
	if p.Prompts == nil {
		p.Prompts = []preset{}
	}
	if p.Model == "" {
		p.Model = "qwen2"
	}
	return p, e
}
func (s *Studio) storePreferences(p preferences) error {
	data, e := json.Marshal(p)
	if e != nil {
		return e
	}
	name := filepath.Join(s.data, "voice.json")
	tmp, e := os.CreateTemp(s.data, ".voice-")
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	_, e = tmp.Write(data)
	err := tmp.Close()
	if e != nil {
		return e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}
func lookup(items []preset, id string) *preset {
	for i := range items {
		if items[i].ID == id && id != "" {
			return &items[i]
		}
	}
	return nil
}
func (s *Studio) refPath(id string) string { return filepath.Join(s.data, "voices", id+".wav") }
func wavOK(b []byte) bool {
	if len(b) < 44 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" || int(binary.LittleEndian.Uint32(b[4:]))+8 != len(b) {
		return false
	}
	hz, stride, n := 0, 0, 0
	for i := 12; i+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[i+4:]))
		end := i + 8 + size
		if end > len(b) {
			return false
		}
		switch string(b[i : i+4]) {
		case "fmt ":
			if size < 16 || hz != 0 {
				return false
			}
			d := b[i+8 : end]
			hz = int(binary.LittleEndian.Uint32(d[4:]))
			stride = 2 * int(binary.LittleEndian.Uint16(d[2:]))
			if binary.LittleEndian.Uint16(d) != 1 || binary.LittleEndian.Uint16(d[14:]) != 16 || int(binary.LittleEndian.Uint16(d[12:])) != stride || stride < 2 || stride > 4 || hz < 8000 || hz > 96000 {
				return false
			}
		case "data":
			if hz == 0 || n != 0 {
				return false
			}
			n = size
		}
		i = end + size%2
	}
	return stride > 0 && n%stride == 0 && n >= hz*stride && n <= 30*hz*stride
}
func (s *Studio) presets(w http.ResponseWriter, r *http.Request) {
	s.voice.mu.Lock()
	defer s.voice.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	p, e := s.preferences()
	if e != nil {
		fail(w, 500, "Проверьте voice.json. Настройки не изменены")
		return
	}
	if r.Method == "GET" {
		if id := r.URL.Query().Get("preview"); id != "" {
			if lookup(p.Voices, id) == nil || filepath.Base(id) != id {
				fail(w, 404, "Голос не найден")
				return
			}
			w.Header().Set("Content-Type", "audio/wav")
			http.ServeFile(w, r, s.refPath(id))
			return
		}
		writeJSON(w, 200, p)
		return
	}
	if r.Method != "POST" {
		fail(w, 405, "POST")
		return
	}
	var old, newFile string
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 13<<20)
		if r.ParseMultipartForm(13<<20) != nil {
			fail(w, 400, "Максимум 12 МиБ")
			return
		}
		defer r.MultipartForm.RemoveAll()
		id, name, text := r.FormValue("id"), strings.TrimSpace(r.FormValue("name")), strings.TrimSpace(r.FormValue("text"))
		if name == "" || utf8.RuneCountInString(name) > 160 || len(name) > 640 || utf8.RuneCountInString(text) > 3000 || len(text) > 12000 {
			fail(w, 400, "Проверьте имя и текст образца")
			return
		}
		a := lookup(p.Voices, id)
		if id != "" && a == nil {
			fail(w, 404, "Такого голоса нет")
			return
		}
		file, _, err := r.FormFile("reference")
		if err == nil {
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, (12<<20)+1))
			if err != nil || len(data) > 12<<20 || !wavOK(data) || r.FormValue("consent") != "yes" {
				fail(w, 400, "Нужен разрешённый PCM16 WAV 1–30 с, до 12 МиБ")
				return
			}
			if e = os.MkdirAll(filepath.Join(s.data, "voices"), 0700); e != nil {
				fail(w, 500, "Не удалось создать каталог")
				return
			}
			if a != nil {
				old = a.ID
			} else {
				p.Voices = append(p.Voices, preset{})
				a = &p.Voices[len(p.Voices)-1]
			}
			a.ID = secret()
			newFile = s.refPath(a.ID)
			if e = os.WriteFile(newFile, data, 0600); e != nil {
				fail(w, 500, "Не удалось сохранить образец")
				return
			}
		} else if a == nil || err != http.ErrMissingFile {
			fail(w, 400, "Выберите WAV")
			return
		}
		a.Name = name
		a.Text = text
		p.Voice = a.ID
	} else {
		var q struct {
			Action, ID, Name, Text string
			Settings               preferences
		}
		if decode(r, 32768, &q) != nil {
			fail(w, 400, "Проверьте параметры")
			return
		}
		switch q.Action {
		case "settings":
			a := q.Settings
			if a.Model == "" {
				a.Model = p.Model
			}
			validModel := a.Model == "qwen2" || a.Model == "qwen4" || a.Model == "qwen08"
			if len(s.models) > 0 {
				m, err := s.find(a.Model)
				validModel = err == nil && m.Kind == "chat"
			}
			valid := func(items []preset, id string) bool { return id == "" || lookup(items, id) != nil }
			if !validModel || (!valid(p.Voices, a.Voice) && a.Voice != "silero") || !valid(p.Prompts, a.ChatPrompt) || !valid(p.Prompts, a.VoicePrompt) || len(a.Device) > 512 || (a.Language != "ru" && a.Language != "en" && a.Language != "auto") || a.Threshold < .35 || a.Threshold > .85 || a.Silence < 320 || a.Silence > 1760 || a.Maximum < 3 || a.Maximum > 30 {
				fail(w, 400, "Недопустимые параметры голоса")
				return
			}
			a.Prompts = p.Prompts
			a.Voices = p.Voices
			p = a
		case "prompt":
			name, text := strings.TrimSpace(q.Name), strings.TrimSpace(q.Text)
			if name == "" || utf8.RuneCountInString(name) > 160 || len(name) > 640 || text == "" || utf8.RuneCountInString(text) > 4000 || len(text) > 16000 {
				fail(w, 400, "Укажите имя и инструкцию до 4000 символов")
				return
			}
			a := lookup(p.Prompts, q.ID)
			if q.ID == "" {
				p.Prompts = append(p.Prompts, preset{ID: secret()})
				a = &p.Prompts[len(p.Prompts)-1]
			}
			if a == nil {
				fail(w, 404, "Инструкция не найдена")
				return
			}
			a.Name = name
			a.Text = text
		case "removeVoice":
			for i, x := range p.Voices {
				if x.ID == q.ID {
					old = x.ID
					p.Voices = append(p.Voices[:i], p.Voices[i+1:]...)
					if old == p.Voice {
						p.Voice = ""
					}
					break
				}
			}
		case "removePrompt":
			for i, x := range p.Prompts {
				if x.ID == q.ID {
					p.Prompts = append(p.Prompts[:i], p.Prompts[i+1:]...)
					if p.ChatPrompt == x.ID {
						p.ChatPrompt = ""
					}
					if p.VoicePrompt == x.ID {
						p.VoicePrompt = ""
					}
					break
				}
			}
		default:
			fail(w, 400, "Неизвестная команда")
			return
		}
	}
	if e = s.storePreferences(p); e != nil {
		if newFile != "" {
			os.Remove(newFile)
		}
		fail(w, 500, "Не удалось сохранить пресет")
		return
	}
	if old != "" && filepath.Base(old) == old {
		os.Remove(s.refPath(old))
	}
	writeJSON(w, 200, p)
}
func (s *Studio) stopSpeech() {
	s.voice.speechMu.Lock()
	sp := s.voice.speech
	s.voice.speech = nil
	s.voice.speechMu.Unlock()
	if sp != nil {
		_ = sp.in.Close()
		if sp.cmd.Process != nil {
			_ = sp.cmd.Process.Kill()
		}
		<-sp.done
	}
}
func (s *Studio) speechPID() int {
	s.voice.speechMu.Lock()
	defer s.voice.speechMu.Unlock()
	if sp := s.voice.speech; sp != nil && sp.cmd.Process != nil {
		select {
		case <-sp.done:
			s.voice.speech = nil
		default:
			return sp.cmd.Process.Pid
		}
	}
	return 0
}
func (s *Studio) offloadSpeech(now time.Time, maxIdle time.Duration) {
	s.voice.speechMu.Lock()
	sp := s.voice.speech
	if sp == nil {
		s.voice.speechMu.Unlock()
		return
	}
	dead := false
	select {
	case <-sp.done:
		dead = true
	default:
	}
	idle := now.Sub(sp.used) >= maxIdle
	s.voice.speechMu.Unlock()
	if dead || idle {
		s.stopSpeech()
	}
}
func (s *Studio) ensureSpeech() (*speechRuntime, error) {
	s.voice.speechMu.Lock()
	if sp := s.voice.speech; sp != nil {
		select {
		case <-sp.done:
			s.voice.speech = nil
		default:
			sp.used = time.Now()
			s.voice.speechMu.Unlock()
			return sp, nil
		}
	}
	s.voice.speechMu.Unlock()
	cmd := exec.Command(s.mediaPython, "-B", "-u", filepath.Join(filepath.Dir(s.worker), "voice.py"), "--resident")
	in, e := cmd.StdinPipe()
	if e != nil {
		return nil, errors.New("Ошибка ввода")
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		in.Close()
		return nil, errors.New("Ошибка вывода")
	}
	if e = cmd.Start(); e != nil {
		in.Close()
		return nil, errors.New("Не удалось запустить локальную речь")
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 65536), 1<<20)
	sp := &speechRuntime{cmd: cmd, in: in, out: sc, done: make(chan struct{}), used: time.Now()}
	go func() {
		_ = cmd.Wait()
		close(sp.done)
	}()
	s.voice.speechMu.Lock()
	s.voice.speech = sp
	s.voice.speechMu.Unlock()
	return sp, nil
}
func (s *Studio) lockVoice(w http.ResponseWriter, ctx context.Context) bool {
	select {
	case s.gate <- struct{}{}:
		return true
	default:
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case s.gate <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	case <-timer.C:
		fail(w, 409, "Другая локальная задача уже выполняется")
		return false
	}
}
func (s *Studio) voiceFrame(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "POST")
		return
	}
	var q struct {
		ID, PCM        string
		Finish, Cancel bool
	}
	if decode(r, 100000, &q) != nil {
		fail(w, 400, "Неверный пакет")
		return
	}
	v := &s.voice
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.id == "" || v.id != q.ID {
		fail(w, 409, "Запись уже закрыта")
		return
	}
	if q.Cancel {
		v.cancel()
		writeJSON(w, 200, true)
		return
	}
	raw, e := base64.StdEncoding.DecodeString(q.PCM)
	if v.frames == nil || e != nil || (!q.Finish && (len(raw) == 0 || len(raw)%2 != 0 || len(raw) > 32768)) {
		fail(w, 400, "Неверный блок PCM")
		return
	}
	b, _ := json.Marshal(map[string]any{"id": q.ID, "pcm": q.PCM, "finish": q.Finish})
	select {
	case v.frames <- b:
		writeJSON(w, 200, true)
	default:
		v.cancel()
		fail(w, 429, "Микрофон опережает обработку. Повторите запись")
	}
}
func (s *Studio) voiceTurn(w http.ResponseWriter, r *http.Request) {
	var q struct{ ID, Mode, Text string }
	if r.Method != "POST" || decode(r, 16384, &q) != nil || len(q.ID) < 10 || len(q.ID) > 100 || (q.Mode != "ptt" && q.Mode != "auto" && q.Mode != "speak") {
		fail(w, 400, "Неверный сеанс")
		return
	}
	if !s.lockVoice(w, r.Context()) {
		return
	}
	defer s.unlock()
	p, e := s.preferences()
	if e != nil {
		fail(w, 500, "Проверьте voice.json")
		return
	}
	policy := s.getPolicy()
	s.beginMemoryEpoch()
	if reason := s.memoryReason(policy, s.residentRSS(), true); reason != "" {
		s.stop()
		fail(w, 409, reason)
		return
	}
	arg := map[string]any{"id": q.ID, "op": "listen", "mode": q.Mode, "threshold": p.Threshold, "silence": p.Silence, "maximum": p.Maximum, "language": p.Language}
	need := 2100
	limit := policy.capacity()
	speak := q.Mode == "speak"
	resident := !speak
	if speak {
		if strings.TrimSpace(q.Text) == "" || len(q.Text) > 6000 {
			fail(w, 400, "Нет текста для озвучивания или ответ слишком длинный")
			return
		}
		m, _ := s.find("vox")
		arg["op"] = "speak"
		arg["model"] = m.Path
		arg["text"] = q.Text
		if a := lookup(p.Voices, p.Voice); a != nil && filepath.Base(a.ID) == a.ID {
			arg["path"] = s.refPath(a.ID)
			arg["reference"] = a.Text
		}
		// Only the transformer layers use compact weights on 16 GiB machines.
		_, _, need = estimates(m, 0)
		if physicalMiB() <= 16384 {
			need = 4352
			arg["compact"] = true
		}
		limit = policy.capacity()
		lower := strings.ToLower(q.Text)
		hasRU := strings.ContainsAny(lower, "абвгдеёжзийклмнопрстуфхцчшщъыьэюя")
		hasEN := strings.ContainsAny(lower, "abcdefghijklmnopqrstuvwxyz")
		if p.Voice == "silero" || (p.Voice == "" && (hasRU || (p.Language != "en" && !hasEN))) {
			arg["fast"] = true
			need = 1152
			resident = true
		}
	}
	free := func() int { return s.availableMiB(policy) }
	warmSpeech := 0
	if spid := s.speechPID(); spid > 0 {
		if resident {
			warmSpeech = int(runtimeRSS(spid))
		} else if free() < need || int(runtimeRSS(spid))+need > limit {
			s.stopSpeech()
			for i := 0; i < 4 && free() < need && r.Context().Err() == nil; i++ {
				time.Sleep(100 * time.Millisecond)
			}
		}
	}
	s.mu.Lock()
	a := s.active
	s.mu.Unlock()
	if a != nil {
		model, _ := s.find(a.Model)
		_, _, chat := estimates(model, a.Context)
		if max(chat, int(runtimeRSS(a.PID)))+need > policy.capacity() || free()+warmSpeech < need {
			if !resident && s.speechPID() > 0 {
				s.stopSpeech()
			}
			if max(chat, int(runtimeRSS(a.PID)))+need > policy.capacity() || free()+warmSpeech < need {
				s.mu.Lock()
				cur := s.active
				s.active = nil
				s.mu.Unlock()
				if cur != nil {
					_ = cur.Cmd.Process.Kill()
					<-cur.Done
				}
				a = nil
				for i := 0; i < 6 && free()+warmSpeech < need && r.Context().Err() == nil; i++ {
					time.Sleep(180 * time.Millisecond)
				}
			}
		}
	}
	if limit < need || free()+warmSpeech < need {
		fail(w, 409, "Недостаточно памяти в общем бюджете RAM и swap. Закройте тяжёлые задачи или выберите меньшую модель.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	v := &s.voice
	v.mu.Lock()
	v.id = q.ID
	v.cancel = cancel
	var frames chan []byte
	if !speak {
		frames = make(chan []byte, 64)
	}
	v.frames = frames
	v.mu.Unlock()
	defer func() { v.mu.Lock(); v.id = ""; v.frames = nil; v.cancel = nil; v.mu.Unlock() }()

	var (
		pid   int
		in    io.WriteCloser
		lines *bufio.Scanner
		cmd   *exec.Cmd
		sp    *speechRuntime
	)
	if resident {
		sp, e = s.ensureSpeech()
		if e != nil {
			fail(w, 500, e.Error())
			return
		}
		pid = sp.cmd.Process.Pid
		in = sp.in
		lines = sp.out
	} else {
		cmd = exec.CommandContext(ctx, s.mediaPython, "-B", "-u", filepath.Join(filepath.Dir(s.worker), "voice.py"))
		in, e = cmd.StdinPipe()
		if e != nil {
			fail(w, 500, "Ошибка ввода")
			return
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			in.Close()
			fail(w, 500, "Ошибка вывода")
			return
		}
		if err = cmd.Start(); err != nil {
			in.Close()
			fail(w, 500, "Не удалось запустить локальную речь")
			return
		}
		pid = cmd.Process.Pid
		lines = bufio.NewScanner(out)
		lines.Buffer(make([]byte, 65536), 1<<20)
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	stream(w, map[string]any{"type": "loading"})

	turnDone := make(chan struct{})
	turnClosed := false
	closeTurn := func() {
		if !turnClosed {
			close(turnDone)
			turnClosed = true
		}
	}
	if resident {
		go func() {
			select {
			case <-turnDone:
			case <-ctx.Done():
				s.stopSpeech()
			}
		}()
	}
	go func() {
		if !resident {
			defer in.Close()
		}
		if json.NewEncoder(in).Encode(arg) != nil || speak {
			return
		}
		for {
			select {
			case <-turnDone:
				return
			case <-ctx.Done():
				return
			case b := <-frames:
				if _, e := in.Write(append(b, '\n')); e != nil {
					return
				}
			}
		}
	}()
	type result struct {
		peak   float64
		reason string
	}
	resultCh := make(chan result, 1)
	go func() {
		tick := time.NewTicker(220 * time.Millisecond)
		defer tick.Stop()
		res := result{peak: runtimeRSS(pid)}
		n := 0
		defer func() { resultCh <- res }()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				rss := runtimeRSS(pid)
				res.peak = max(rss, res.peak)
				n++
				total := rss
				if a != nil {
					total += runtimeRSS(a.PID)
					if a.Cmd != nil && a.Cmd.Process != nil {
						total += runtimeRSS(a.Cmd.Process.Pid)
					}
				}
				if !resident {
					if spid := s.speechPID(); spid > 0 {
						total += runtimeRSS(spid)
					}
				}
				if reason := s.memoryReason(policy, total, n%5 == 0); reason != "" {
					res.reason = reason
					cancel()
					return
				}
			}
		}
	}()
	var last json.RawMessage
	var lastType string
	for lines.Scan() {
		var ev struct{ Type string }
		line := lines.Bytes()
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if ev.Type == "transcript" || ev.Type == "empty" || ev.Type == "complete" || ev.Type == "error" {
			last = append(json.RawMessage{}, line...)
			lastType = ev.Type
			if resident {
				break
			}
			continue
		}
		stream(w, json.RawMessage(line))
	}
	finalRSS := runtimeRSS(pid)
	var waitErr error
	if resident {
		closeTurn()
		if lines.Err() != nil || last == nil || lastType == "error" {
			s.stopSpeech()
			if last == nil {
				waitErr = errors.New("cancelled")
			}
		} else if sp != nil {
			s.voice.speechMu.Lock()
			sp.used = time.Now()
			s.voice.speechMu.Unlock()
		}
	} else {
		closeTurn()
		if lines.Err() != nil {
			cancel()
		}
		waitErr = cmd.Wait()
	}
	cancel()
	res := <-resultCh
	res.peak = max(res.peak, finalRSS)
	if r.Context().Err() != nil {
		return
	}
	if res.reason == "" {
		res.reason = s.memoryReason(policy, max(res.peak, s.residentRSS()), true)
	}
	if res.reason != "" {
		s.stop()
		stream(w, map[string]any{"type": "error", "error": res.reason})
		return
	}
	if last == nil {
		stream(w, map[string]any{"type": "error", "error": fmt.Sprintf("Речевая задача остановлена (%v)", waitErr)})
		return
	}
	stream(w, map[string]any{"type": "usage", "rss": res.peak})
	stream(w, last)
}
