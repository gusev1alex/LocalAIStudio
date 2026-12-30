package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStudioVoiceWAV(t *testing.T) {
	b := make([]byte, 44+32000)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	copy(b[8:], "WAVEfmt ")
	for offset, n := range map[int]int{16: 16, 20: 1, 22: 1, 24: 16000, 28: 32000, 32: 2, 34: 16, 40: 32000} {
		binary.LittleEndian.PutUint16(b[offset:], uint16(n))
	}
	copy(b[36:], "data")
	if !wavOK(b) {
		t.Fatal("valid mono")
	}
	for _, size := range []int{0, 1, 7, 36, len(b) - 1} {
		if wavOK(b[:size]) {
			t.Fatal("truncated WAV")
		}
	}
	for _, offset := range []int{20, 22, 32, 34, 40} {
		broken := append([]byte(nil), b...)
		broken[offset] = 9
		if wavOK(broken) {
			t.Errorf("accepted corrupt field %d", offset)
		}
	}
}
func TestStudioVoiceTurnIsolation(t *testing.T) {
	s := Studio{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.voice.id = "current"
	s.voice.cancel = cancel
	s.voice.frames = make(chan []byte, 1)
	post := func(q string) int {
		w := httptest.NewRecorder()
		s.voiceFrame(w, httptest.NewRequest("POST", "/api/voice/frame", strings.NewReader(q)))
		return w.Code
	}
	if post(`{"id":"expired","cancel":true}`) != 409 || ctx.Err() != nil {
		t.Fatal("stale cancel")
	}
	if post(`{"id":"current","pcm":"AA=="}`) != 400 {
		t.Fatal("odd byte count")
	}
	if post(`{"id":"current","pcm":"AAA="}`) != 200 {
		t.Fatal("valid frame")
	}
	if post(`{"id":"current","pcm":"AAA="}`) != 429 || ctx.Err() == nil {
		t.Fatal("queue overflow must stop recording")
	}
}
func TestStudioVoicePreferencesPersistence(t *testing.T) {
	dir := t.TempDir()
	s := Studio{data: dir, models: []Model{{ID: "qwen2", Kind: "chat"}, {ID: "qwen4", Kind: "chat"}}}
	longRU := strings.Repeat("а", 1750)
	req := func(method, body string) (*httptest.ResponseRecorder, preferences) {
		w := httptest.NewRecorder()
		s.presets(w, httptest.NewRequest(method, "/api/voice/presets", strings.NewReader(body)))
		var p preferences
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		return w, p
	}
	w, p := req("POST", `{"Action":"prompt","Name":"  Лаконичный  ","Text":"`+longRU+`"}`)
	if w.Code != 200 || len(p.Prompts) != 2 || p.Prompts[1].Name != "Лаконичный" {
		t.Fatalf("utf8 prompt save failed: %d %+v", w.Code, p)
	}
	pid := p.Prompts[1].ID
	p.Model = "qwen4"
	p.SingleTurn = true
	p.Voice = "silero"
	p.Language = "auto"
	p.ChatPrompt = pid
	p.VoicePrompt = pid
	b, _ := json.Marshal(map[string]any{"Action": "settings", "Settings": p})
	w, _ = req("POST", string(b))
	if w.Code != 200 {
		t.Fatalf("settings save failed: %d %s", w.Code, w.Body.String())
	}
	s2 := Studio{data: dir, models: s.models}
	w, loaded := req("GET", "")
	w2 := httptest.NewRecorder()
	s2.presets(w2, httptest.NewRequest("GET", "/api/voice/presets", nil))
	var reloaded preferences
	_ = json.Unmarshal(w2.Body.Bytes(), &reloaded)
	if w.Code != 200 || reloaded.Model != "qwen4" || !reloaded.SingleTurn || reloaded.Voice != "silero" || reloaded.Language != "auto" || reloaded.VoicePrompt != pid || len(reloaded.Voices) != 0 {
		t.Fatalf("reloaded mismatch: %+v vs %+v", loaded, reloaded)
	}
}
