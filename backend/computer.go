package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"net/http"
	"strings"
	"sync"
)

type ComputerPermissions struct {
	Platform        string `json:"platform"`
	ScreenRecording bool   `json:"screen_recording"`
	Accessibility   bool   `json:"accessibility"`
	UIAutomation    bool   `json:"ui_automation"`
	Note            string `json:"note"`
}

type WindowInfo struct {
	PID    int    `json:"pid"`
	ID     int    `json:"id"`
	Owner  string `json:"owner"`
	Title  string `json:"title"`
	Bounds [4]int `json:"bounds"` // x, y, w, h
}

type GUIAction struct {
	Kind string `json:"kind"` // focus, click, type_text, key
	X    int    `json:"x"`
	Y    int    `json:"y"`
	Text string `json:"text,omitempty"`
	Key  string `json:"key,omitempty"`
}

type ComputerDriver interface {
	Permissions() ComputerPermissions
	ListWindows() ([]WindowInfo, error)
	CaptureWindow(windowID int) ([]byte, WindowInfo, error)
	ActWindow(win WindowInfo, act GUIAction) error
}

type computerState struct {
	pin         WindowInfo
	mu          sync.Mutex
	optIn       bool
	windowID    int
	windowOwner string
	windowTitle string
	bounds      [4]int
	lastPNG     []byte
	driver      ComputerDriver
}

var sensitiveWindowMarkers = []string{
	"local ai studio", "localai studio", "localaistudio", "terminal", "powershell", "cmd.exe", "keychain", "связка ключей", "1password", "bitwarden", "keepass",
	"passwords", "пароли", "telegram", "messages", "сообщения",
	"whatsapp", "signal", "mail", "почта", "authenticator",
	"credential", "wallet", "кошелек", "банк", "bank", "private", "инкогнито",
}

func isSensitiveWindow(owner, title string) bool {
	combined := strings.ToLower(owner + " " + title)
	for _, marker := range sensitiveWindowMarkers {
		if strings.Contains(combined, marker) {
			return true
		}
	}
	return false
}

func (s *Studio) compDriver() ComputerDriver {
	s.computer.mu.Lock()
	defer s.computer.mu.Unlock()
	if s.computer.driver == nil {
		s.computer.driver = newPlatformComputerDriver()
	}
	return s.computer.driver
}

func (s *Studio) computerSnapshot() map[string]any {
	drv := s.compDriver()
	perms := drv.Permissions()
	s.computer.mu.Lock()
	defer s.computer.mu.Unlock()
	return map[string]any{
		"opt_in":       s.computer.optIn,
		"window_id":    s.computer.windowID,
		"window_owner": s.computer.windowOwner,
		"window_title": s.computer.windowTitle,
		"bounds":       s.computer.bounds,
		"has_preview":  len(s.computer.lastPNG) > 0,
		"permissions":  perms,
	}
}

func (s *Studio) handleComputerState(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		writeJSON(w, 200, s.computerSnapshot())
		return
	}
	if r.Method != "POST" {
		fail(w, 405, "POST only")
		return
	}
	if !s.lock(w) {
		return
	}
	defer s.unlock()
	var q struct {
		OptIn    bool `json:"opt_in"`
		WindowID int  `json:"window_id"`
	}
	if decode(r, 4096, &q) != nil {
		fail(w, 400, "Некорректные параметры Computer Use")
		return
	}
	drv := s.compDriver()
	var picked WindowInfo
	if q.OptIn && q.WindowID > 0 {
		wins, err := drv.ListWindows()
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		found := false
		for _, item := range wins {
			if item.ID == q.WindowID {
				picked = item
				found = true
				break
			}
		}
		if !found {
			fail(w, 404, "Выбранное окно не найдено или скрыто фильтром приватности")
			return
		}
	}
	s.computer.mu.Lock()
	s.computer.optIn = q.OptIn
	s.computer.pin = picked
	s.computer.lastPNG = nil
	if !q.OptIn || q.WindowID <= 0 {
		s.computer.windowID = 0
		s.computer.windowOwner = ""
		s.computer.windowTitle = ""
		s.computer.bounds = [4]int{}
		s.computer.lastPNG = nil
	} else {
		s.computer.windowID = picked.ID
		s.computer.windowOwner = picked.Owner
		s.computer.windowTitle = picked.Title
		s.computer.bounds = picked.Bounds
	}
	s.computer.mu.Unlock()
	writeJSON(w, 200, s.computerSnapshot())
}

func (s *Studio) handleComputerWindows(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		fail(w, 405, "GET only")
		return
	}
	if r.URL.Query().Get("consent") != "once" {
		fail(w, 403, "Подтвердите показ списка окон")
		return
	}
	wins, err := s.compDriver().ListWindows()
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"windows": wins, "permissions": s.compDriver().Permissions()})
}

func (s *Studio) handleComputerPreview(w http.ResponseWriter, r *http.Request) {
	s.computer.mu.Lock()
	png := append([]byte(nil), s.computer.lastPNG...)
	s.computer.mu.Unlock()
	if len(png) == 0 {
		fail(w, 404, "Снимок окна ещё не запрашивался")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = w.Write(png)
}

type accessDriver interface {
	access(WindowInfo, GUIAction) (json.RawMessage, error)
}

func (s *Studio) pinnedComputer(id int, act GUIAction) (map[string]any, error) {
	drv := s.compDriver()
	s.computer.mu.Lock()
	defer s.computer.mu.Unlock()
	w := s.computer.pin
	if !s.computer.optIn || id <= 0 || id != w.ID || isSensitiveWindow(w.Owner, w.Title) {
		return nil, refused
	}
	if act.Kind != "observe" && act.Kind != "click" && act.Kind != "type_text" && act.Kind != "scroll" {
		return nil, refused
	}
	if act.X < 0 || act.Y < 0 || act.X >= w.Bounds[2] || act.Y >= w.Bounds[3] || len(act.Text) > 500 || privateData.MatchString(act.Text) {
		return nil, refused
	}
	if d, ok := drv.(accessDriver); ok {
		if w.PID <= 0 {
			return nil, refused
		}
		obs, e := d.access(w, act)
		if e != nil {
			return nil, e
		}
		if act.Kind != "observe" {
			return map[string]any{"ok": true, "action": act.Kind}, nil
		}
		if privateData.Match(obs) || !json.Valid(obs) {
			return nil, refused
		}
		return map[string]any{"window_id": id, "bounds": w.Bounds, "controls": obs, "mode": "accessibility"}, nil
	}
	wins, e := drv.ListWindows()
	if e != nil {
		return nil, e
	}
	for _, candidate := range wins {
		if candidate == w && act.Kind != "observe" {
			return map[string]any{"action": act.Kind}, drv.ActWindow(w, act)
		}
	}
	return nil, refused
}
func (s *Studio) computerObserveApproved(id int) (map[string]any, error) {
	return s.pinnedComputer(id, GUIAction{Kind: "observe"})
}
func (s *Studio) computerActApproved(id int, a GUIAction) (map[string]any, error) {
	return s.pinnedComputer(id, a)
}
func accessWindow(w WindowInfo, a GUIAction, ps string) (json.RawMessage, error) {
	input, _ := json.Marshal(map[string]any{"window": w, "action": a})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	exe, e := os.Executable()
	if e != nil {
		return nil, e
	}
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(exe), "WindowAX"))
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", ps)
		input = []byte(base64.StdEncoding.EncodeToString(input) + "\n")
	}
	cmd.Stdin = bytes.NewReader(input)
	b, e := cmd.Output()
	if e != nil || len(b) > 32768 {
		return nil, errors.New("Управление недоступно. Проверьте разрешения, положение окна и выбранный элемент")
	}
	return b, nil
}
