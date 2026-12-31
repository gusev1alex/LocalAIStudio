package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Validate model arguments before rendering an approval. Small local models
// sometimes omit args or send the wrong shape; those are recoverable model
// errors, not an authorization request for the user to debug.
func preflightAgentTool(run *AgentRun, call agentCall) error {
	root := run.root
	switch call.Tool {
	case "web_search", "web_fetch", "knowledge_search":
		_, err := validateAgentWeb(run, call.Tool, call.Args)
		return err
	case "project_check":
		if runtime.GOOS != "darwin" {
			return errors.New("Изолированный project_check пока доступен только на macOS; не запускайте код проекта вне песочницы")
		}
		_, e := parseProjectCheck(root, call.Args)
		return e
	case "git_inspect":
		if runtime.GOOS != "darwin" {
			return errors.New("Защищённый git_inspect пока доступен только на macOS")
		}
		_, e := parseGitInspect(root, call.Args)
		return e
	case "write_file", "patch_file", "diff_file", "delete_file":
		var q editRequest
		var fields map[string]json.RawMessage
		invalid := func() error {
			switch call.Tool {
			case "write_file":
				return errors.New(`Invalid write_file args. Use {"tool":"write_file","args":{"path":"file.go","content":"actual file content"}}. A relative path and string content are required.`)
			case "delete_file":
				return errors.New(`Invalid delete_file args. Use {"tool":"delete_file","args":{"path":"file.go"}}. An existing relative file is required.`)
			default:
				return fmt.Errorf(`Invalid %s args. Use {"tool":%q,"args":{"path":"file.go","before":"exact existing text","after":"replacement text"}}.`, call.Tool, call.Tool)
			}
		}
		if root == nil || decodeStrictAgentArgs(call.Args, &q) != nil || json.Unmarshal(call.Args, &fields) != nil || q.Path == "" || q.Path == "." || scoped(root, q.Path) != nil {
			return invalid()
		}
		allowed := map[string]bool{"path": true}
		switch call.Tool {
		case "write_file":
			allowed["content"] = true
		case "patch_file", "diff_file":
			allowed["before"] = true
			allowed["after"] = true
		}
		present := map[string]bool{}
		for k, v := range fields {
			k = strings.ToLower(k)
			if !allowed[k] || len(v) == 0 || v[0] != '"' {
				return invalid()
			}
			present[k] = true
		}
		for k := range allowed {
			if !present[k] {
				return invalid()
			}
		}
		if call.Tool == "write_file" {
			if len(q.Content) > 512<<10 || privateData.MatchString(q.Content) {
				return errors.New("Файл слишком большой или содержит защищённые данные. Разбейте код на безопасные файлы; не записывайте секреты.")
			}
			if _, e := root.Lstat(q.Path); os.IsNotExist(e) {
				return nil
			}
			if _, e := readText(root, q.Path); e != nil {
				return errors.New("Существующий файл недоступен для изменения")
			}
			return nil
		}
		old, e := readText(root, q.Path)
		if e != nil {
			return errors.New("Существующий файл недоступен; сначала list_dir/read_file")
		}
		if call.Tool == "patch_file" || call.Tool == "diff_file" {
			if q.Before == "" || strings.Count(old, q.Before) != 1 {
				return errors.New("before должен совпасть ровно один раз; перечитайте актуальный файл и выберите точный фрагмент")
			}
			newText := strings.Replace(old, q.Before, q.After, 1)
			if len(newText) > 512<<10 || privateData.MatchString(newText) {
				return errors.New("Изменение слишком большое или содержит защищённые данные")
			}
		}
	case "run_command":
		return preflightBoundedCommand(root, call.Args)
	case "computer_observe_window":
		var q struct {
			WindowID int `json:"window_id"`
		}
		if decodeStrictAgentArgs(call.Args, &q) != nil || q.WindowID <= 0 {
			return errors.New("computer_observe_window requires a selected positive window_id from computer_status")
		}
	case "computer_act_window":
		var q struct {
			WindowID int    `json:"window_id"`
			Kind     string `json:"kind"`
			X        int    `json:"x"`
			Y        int    `json:"y"`
			Text     string `json:"text"`
			Key      string `json:"key"`
		}
		if decodeStrictAgentArgs(call.Args, &q) != nil || q.WindowID <= 0 || q.X < 0 || q.Y < 0 || len(q.Text) > 500 || privateData.MatchString(q.Text) || (q.Kind != "click" && q.Kind != "type_text" && q.Kind != "scroll") {
			return errors.New("computer_act_window requires window_id, kind click/type_text/scroll, and valid local x/y and text/key")
		}
	}
	return nil
}

func preflightBoundedCommand(r *os.Root, raw json.RawMessage) error {
	var q struct {
		Program, Cwd string
		Args         []string
	}
	hint := errors.New(`run_command only supports version, python3 -m py_compile FILE.py, or javac FILE.java. Use project_check for Go builds/tests or Python/Node tests. No shell/eval.`)
	if r == nil || decodeStrictAgentArgs(raw, &q) != nil || (q.Cwd != "" && q.Cwd != ".") {
		return hint
	}
	a := q.Args
	files := []string{}
	ext := ""
	switch {
	case len(a) == 1 && a[0] == "--version" && (q.Program == "java" || q.Program == "javac" || q.Program == "python3" || q.Program == "git"):
		return nil
	case q.Program == "go" && len(a) == 1 && a[0] == "version":
		return nil
	case q.Program == "python3" && len(a) >= 3 && a[0] == "-m" && a[1] == "py_compile":
		files = a[2:]
		ext = ".py"
	case q.Program == "javac" && len(a) > 0:
		files = a
		ext = ".java"
	default:
		return hint
	}
	if len(files) > 16 {
		return hint
	}
	for _, p := range files {
		if scoped(r, p) != nil || filepath.Ext(p) != ext || !regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`).MatchString(p) {
			return hint
		}
		if _, e := readText(r, p); e != nil {
			return errors.New("Исходный файл недоступен: " + p)
		}
	}
	return nil
}
