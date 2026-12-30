package main

import (
	"bytes"

	"errors"
	"fmt"

	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

var blockedFilePatterns = []string{
	".env", ".ed25519", ".pem", ".key", ".p12", ".pfx", ".kdbx",
	"id_rsa", "id_ed25519", "id_ecdsa", "authorized_keys", "known_hosts",
	"launcher_accounts", "credentials", "client_secret", "cookies.sqlite",
	"login data", "keychain", ".netrc", ".npmrc", ".pypirc",
}

func isSensitivePathName(rel string) bool {
	lower := strings.ToLower(filepath.ToSlash(rel))
	parts := strings.Split(lower, "/")
	for _, part := range parts {
		if part == ".ssh" || part == ".gnupg" || part == ".aws" || part == ".kube" {
			return true
		}
		if strings.HasPrefix(part, ".las-trash-") || strings.HasPrefix(part, ".env") || part == ".git" || part == ".localai-studio-release" || strings.Contains(part, "password") || strings.Contains(part, "secret") || strings.Contains(part, "token") || strings.Contains(part, ".sqlite") || part == "saves" || part == "local storage" {
			return true
		}
		for _, pat := range blockedFilePatterns {
			if part == pat || strings.HasSuffix(part, pat) || (len(pat) > 4 && strings.Contains(part, pat)) {
				return true
			}
		}
	}
	if strings.Contains(lower, ".git/config") || strings.Contains(lower, ".git/credentials") {
		return true
	}
	return false
}

func validateWorkspaceRoot(wsPath, home, dataDir string) (string, error) {
	wsPath = strings.TrimSpace(wsPath)
	if wsPath == "" {
		wsPath = filepath.Join(dataDir, "workspaces", "default")
	}
	abs, err := filepath.Abs(wsPath)
	if err != nil {
		return "", errors.New("Некорректный путь workspace")
	}
	if !filepath.IsAbs(wsPath) || strings.HasPrefix(wsPath, "\\\\") {
		return "", refused
	}
	realWS, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", errors.New("Не удалось проверить симлинки workspace")
	}
	realHome, _ := filepath.EvalSymlinks(home)
	cleanWS := filepath.Clean(realWS)
	data, _ := filepath.EvalSymlinks(dataDir)
	if data != "" && (strings.EqualFold(cleanWS, data) || strings.HasPrefix(strings.ToLower(data), strings.ToLower(cleanWS)+string(os.PathSeparator)) || strings.HasPrefix(strings.ToLower(cleanWS), strings.ToLower(data)+string(os.PathSeparator)) && !strings.HasPrefix(cleanWS, filepath.Join(data, "workspaces")+string(os.PathSeparator))) {
		return "", refused
	}
	if filepath.Dir(cleanWS) == cleanWS || cleanWS == "/" || cleanWS == `C:\` || len(cleanWS) <= 4 {
		return "", errors.New("Корень диска не может быть workspace агента")
	}
	if realHome != "" && strings.EqualFold(cleanWS, filepath.Clean(realHome)) {
		return "", errors.New("Домашняя папка целиком не может быть workspace; выберите отдельный каталог проекта")
	}
	forbiddenPrefixes := []string{"/System", "/Library", "/Applications", "/etc", "/private/etc", "/var", "/usr", `C:\Windows`, `C:\Program Files`, `C:\Program Files (x86)`}
	for _, pre := range forbiddenPrefixes {
		if strings.EqualFold(cleanWS, pre) || strings.HasPrefix(strings.ToLower(cleanWS), strings.ToLower(pre)+string(filepath.Separator)) {
			// Exception: allow subdirectories strictly inside Local AI Studio's own Application Support / LocalAppData dataDir!
			realData, _ := filepath.EvalSymlinks(dataDir)
			if realData != "" && strings.HasPrefix(cleanWS, filepath.Clean(realData)+string(filepath.Separator)) {
				continue
			}
			return "", fmt.Errorf("Системный каталог %s запрещён для workspace", pre)
		}
	}
	if isSensitivePathName(cleanWS) {
		return "", errors.New("Каталог содержит защищённые ключи или учётные данные")
	}
	return cleanWS, nil
}

var allowedPrograms = map[string]bool{
	"java": true, "javac": true, "jar": true,
	"gradle": true,
	"go":     true, "python3": true, "python": true, "git": true,
}

func resolveAllowedExecutable(realWS, prog string) (string, error) {
	prog = strings.TrimSpace(prog)
	if !allowedPrograms[prog] {
		return "", fmt.Errorf("Команда %q не входит в список разрешённых инструментов (разрешены: java, javac, jar, gradle, go, python3, git status/diff/log). Произвольный shell запрещён.", prog)
	}
	if prog == "gradle" {
		if p, err := exec.LookPath("gradle"); err == nil {
			return p, nil
		}
		if home, err := os.UserHomeDir(); err == nil {
			ext := ""
			if runtime.GOOS == "windows" {
				ext = ".bat"
			}
			matches, _ := filepath.Glob(filepath.Join(home, ".gradle", "wrapper", "dists", "gradle-*", "*", "gradle-*", "bin", "gradle"+ext))
			if len(matches) > 0 {
				return matches[len(matches)-1], nil
			}
		}
	}
	if (prog == "java" || prog == "javac" || prog == "jar") && runtime.GOOS == "darwin" {
		if out, err := exec.Command("/usr/libexec/java_home").Output(); err == nil {
			candidate := filepath.Join(strings.TrimSpace(string(out)), "bin", prog)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil
			}
		}
	}
	p, err := exec.LookPath(prog)
	if err != nil {
		return "", fmt.Errorf("Инструмент %s не установлен в системе", prog)
	}
	return p, nil
}

type cappedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	orig := len(p)
	rem := c.max - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			p = p[:rem]
		}
		c.buf.Write(p)
	}
	return orig, nil
}
