package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Project checks execute only in a new private copy, never directly from the
// user's project. The tool is explicitly approved per invocation. Untrusted
// project code must not execute if OS enforcement is unavailable.
type projectCheckRequest struct {
	Program             string   `json:"program"`
	Args                []string `json:"args"`
	Cwd                 string   `json:"cwd,omitempty"`
	Output              string   `json:"output,omitempty"`
	OfflineDependencies bool     `json:"offline_dependencies,omitempty"`
	cachePlan           projectCachePlan
}

var projectPackage = regexp.MustCompile(`^\./[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)

func parseProjectCheck(root *os.Root, raw json.RawMessage) (projectCheckRequest, error) {
	var q projectCheckRequest
	if err := decodeStrictAgentArgs(raw, &q); err != nil {
		return q, err
	}
	if q.Cwd == "" {
		q.Cwd = "."
	}
	if root == nil || scoped(root, q.Cwd) != nil {
		return q, refused
	}
	info, e := root.Lstat(q.Cwd)
	if e != nil || !info.IsDir() {
		return q, refused
	}
	switch q.Program {
	case "go":
		if len(q.Args) != 2 || (q.Args[0] != "test" && q.Args[0] != "build" && q.Args[0] != "list") {
			return q, errors.New("Допустимы go test/build/list с одним пакетом, например ./...")
		}
		name := q.Args[1]
		if name != "." && name != "./..." && (!projectPackage.MatchString(name) || !validProjectPackage(name)) {
			return q, refused
		}
		if name != "." && name != "./..." {
			p := strings.TrimPrefix(name, "./")
			p = strings.TrimSuffix(p, "/...")
			if scoped(root, joinProjectPath(q.Cwd, p)) != nil {
				return q, refused
			}
		}
	case "python3":
		// Tests can import and run source in the private sandbox, not merely
		// compile syntax. No -c, arbitrary module, inline script or CLI flags.
		if len(q.Args) != 3 || q.Args[0] != "-m" || q.Args[1] != "unittest" || q.Args[2] != "discover" {
			return q, errors.New("Допустим python3 -m unittest discover")
		}
	case "node":
		if len(q.Args) != 1 || q.Args[0] != "--test" {
			return q, errors.New("Допустим node --test")
		}
	default:
		return q, errors.New("Проверки проекта: go test/build/list, python3 -m unittest discover, node --test")
	}
	if q.Output != "" {
		if q.Program != "go" || q.Args[0] != "build" || strings.Contains(q.Args[1], "...") || q.Output == "." || !regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`).MatchString(q.Output) || scoped(root, q.Output) != nil || filepath.Ext(q.Output) != "" {
			return q, errors.New("Для выгрузки нужен один Go main package и новый относительный путь к исполняемому файлу без расширения")
		}
		if _, e := root.Lstat(q.Output); !os.IsNotExist(e) {
			return q, errors.New("Файл назначения уже существует или недоступен. Перезапись запрещена")
		}
	}
	if q.OfflineDependencies {
		if q.Program != "go" {
			return q, errors.New("Офлайн-кэш зависимостей доступен только для Go")
		}
		var err error
		q.cachePlan, err = projectCacheManifest(root, q.Cwd)
		if err != nil {
			return q, err
		}
	}
	return q, nil
}

func validProjectPackage(p string) bool {
	n := strings.TrimPrefix(p, "./")
	n = strings.TrimSuffix(n, "/...")
	return n != "" && fs.ValidPath(n) && !strings.Contains(n, "...") && !isSensitivePathName(n)
}
func joinProjectPath(cwd, p string) string {
	if cwd == "." {
		return p
	}
	return cwd + "/" + p
}
func decodeStrictAgentArgs(raw json.RawMessage, out any) error {
	if !uniqueFields(json.NewDecoder(strings.NewReader(string(raw))), 0) {
		return refused
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return refused
	}
	if d.Decode(new(any)) != io.EOF {
		return refused
	}
	return nil
}

// Only source/config/document files are staged. No hidden paths, credentials,
// symlinks, hardlinks, user configuration, generated binaries or caches.
var projectSourceExt = map[string]bool{
	".go": true, ".mod": true, ".sum": true, ".work": true, ".py": true, ".pyi": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true, ".json": true, ".toml": true, ".yaml": true, ".yml": true, ".ini": true, ".cfg": true, ".txt": true, ".md": true, ".rst": true, ".html": true, ".css": true, ".sql": true, ".proto": true, ".xml": true, ".java": true, ".kt": true, ".gradle": true, ".properties": true, ".c": true, ".cc": true, ".cpp": true, ".h": true, ".hpp": true, ".s": true, ".S": true, ".templ": true, ".csv": true,
}
var projectSourceName = map[string]bool{"Makefile": true, "Dockerfile": true, "LICENSE": true, "NOTICE": true, "README": true}
var skippedProjectDir = map[string]bool{"node_modules": true, "__pycache__": true, "build": true, "dist": true, "target": true, "coverage": true, "venv": true, "artifacts": true, "out": true}

type projectSnapshot struct {
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
	Skipped int    `json:"skipped"`
	SHA     string `json:"snapshot_sha256"`
}

func stageProject(ctx context.Context, r *os.Root, dest string) (projectSnapshot, error) {
	var stats projectSnapshot
	h := sha256.New()
	paths := []string{}
	n := 0
	e := fs.WalkDir(r.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		n++
		if n > 12000 {
			return errors.New("Слишком много объектов; выберите отдельный каталог проекта")
		}
		if path == "." {
			return nil
		}
		if scoped(r, path) != nil || (d.IsDir() && skippedProjectDir[d.Name()]) {
			stats.Skipped++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() || (!projectSourceExt[filepath.Ext(path)] && !projectSourceName[d.Name()]) {
			stats.Skipped++
			return nil
		}
		paths = append(paths, path)
		if len(paths) > 4000 {
			return errors.New("Слишком много исходников; выберите отдельный каталог проекта")
		}
		return nil
	})
	if e != nil {
		return stats, e
	}
	sort.Strings(paths)
	for _, p := range paths {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		b, e := readBounded(r, p, 4<<20)
		if e != nil || !utf8.Valid(b) || strings.IndexByte(string(b), 0) >= 0 || privateData.Match(b) {
			stats.Skipped++
			continue
		}
		if stats.Bytes+int64(len(b)) > 96<<20 {
			return stats, errors.New("Исходники превышают 96 МиБ; выберите меньший проект")
		}
		// dest was created privately. No symlinks or executable bits copied.
		target := filepath.Join(dest, filepath.FromSlash(p))
		if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			return stats, e
		}
		if e = os.WriteFile(target, b, 0600); e != nil {
			return stats, e
		}
		_, _ = fmt.Fprintf(h, "%d:%s:%d:", len(p), p, len(b))
		_, _ = h.Write(b)
		stats.Files++
		stats.Bytes += int64(len(b))
	}
	stats.SHA = hex.EncodeToString(h.Sum(nil))
	if stats.Files == 0 {
		return stats, errors.New("В выбранном проекте нет доступных исходников")
	}
	return stats, nil
}

func projectCheckSummary(q projectCheckRequest) string {
	args, _ := json.Marshal(append([]string{q.Program}, q.Args...))
	summary := " · argv=" + string(args) + " · cwd=" + q.Cwd + " · автономная проверка в копии, без сети, результат не устанавливается"
	if q.Output != "" {
		summary += " · соберёт один macOS-исполняемый файл (-o в приватной копии) и сохранит только новый " + q.Output + " · без перезаписи и запуска"
	}
	if q.OfflineDependencies {
		summary += " · разовый импорт только известных публичных SQLite Go модулей из локального кэша, сверка h1 из go.sum (без онлайн-проверки происхождения), manifest SHA-256=" + q.cachePlan.Fingerprint + " · версии: " + strings.Join(q.cachePlan.names(), ", ")
	}

	return summary
}

func runProjectCheck(ctx context.Context, root *os.Root, raw json.RawMessage) (string, int, error) {
	return runProjectCheckApproved(ctx, root, raw, "")
}
func runProjectCheckApproved(ctx context.Context, root *os.Root, raw json.RawMessage, approvalFingerprint string) (string, int, error) {
	q, e := parseProjectCheck(root, raw)
	if e != nil {
		return "", -1, e
	}
	if q.OfflineDependencies && (approvalFingerprint == "" || approvalFingerprint != q.cachePlan.Fingerprint) {
		return "", -1, errors.New("Манифест зависимостей не соответствует разовому подтверждению")
	}
	if runtime.GOOS != "darwin" {
		return "", -1, errors.New("Изолированные проверки проектов пока доступны на macOS. Непроверенный проектный код не будет запущен на этой платформе.")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	base, e := os.MkdirTemp("", "las-project-check-")
	if e != nil {
		return "", -1, e
	}
	defer os.RemoveAll(base)
	base, e = filepath.EvalSymlinks(base)
	if e != nil {
		return "", -1, e
	}
	stage := filepath.Join(base, "source")
	if e = os.Mkdir(stage, 0700); e != nil {
		return "", -1, e
	}
	stats, e := stageProject(ctx, root, stage)
	if e != nil {
		return "", -1, e
	}
	cwd := filepath.Join(stage, filepath.FromSlash(q.Cwd))
	if st, e := os.Stat(cwd); e != nil || !st.IsDir() {
		return "", -1, errors.New("Нет исходников в выбранной подпапке")
	}
	bin, e := trustedProjectExecutable(q.Program)
	if e != nil {
		return "", -1, e
	}
	for _, p := range []string{"home", "tmp", "gocache", "gomodcache", "gopath"} {
		if e = os.Mkdir(filepath.Join(base, p), 0700); e != nil {
			return "", -1, e
		}
	}
	var imported cachedImportStats
	if q.OfflineDependencies {
		stageRoot, err := os.OpenRoot(stage)
		if err != nil {
			return "", -1, err
		}
		stagedPlan, err := projectCacheManifest(stageRoot, q.Cwd)
		stageRoot.Close()
		if err != nil || stagedPlan.Fingerprint != approvalFingerprint {
			return "", -1, errors.New("Манифест изменился после подтверждения или не вошёл в копию")
		}
		imported, err = loadPinnedProjectCache(ctx, base, stagedPlan)
		if err != nil {
			return "", -1, err
		}
	}
	args := append([]string(nil), q.Args...)
	if q.Program == "go" {
		if args[0] == "test" {
			args = append([]string{"test", "-json", "-count=1", "-p=2", "-timeout=60s"}, args[1:]...)
		} else if args[0] == "build" {
			args = append([]string{"build", "-p=2"}, args[1:]...)
			if q.Output != "" {
				if e = os.Mkdir(filepath.Join(base, "compiled"), 0700); e != nil {
					return "", -1, e
				}
				args = append([]string{"build", "-p=2", "-o", filepath.Join(base, "compiled", "service")}, q.Args[1:]...)
			}
		}
	} else if q.Program == "python3" {
		args = append([]string{"-E", "-s", "-B", "-S"}, args...)
	}
	if q.OfflineDependencies {
		args = append([]string{args[0], "-mod=readonly"}, args[1:]...)
	}
	env := projectEnvironment(base, bin)
	out, code, e := runProjectSandbox(ctx, base, cwd, "", bin, args, env)
	testCount, isTest, cleanLogs := verifiedProjectTestCount(q, out)
	out = cleanLogs
	if e == nil && isTest && testCount == 0 {
		e = errors.New("Команда завершилась, но подтверждённых прошедших тестов нет")
		code = -1
	}
	if privateData.MatchString(out) {
		out = "[вывод скрыт: потенциальные секреты]"
	}
	result := map[string]any{"program": q.Program, "args": q.Args, "cwd": q.Cwd, "exit_code": code, "isolated": true, "network": false, "snapshot": stats, "logs": out, "note": "Проверена приватная копия исходников; скрытые файлы, секреты, бинарники и кэши исключены. Зависимости доступны только при наличии в копии (например vendor). Не установка и не запуск сервиса на хосте."}
	if q.OfflineDependencies {
		result["offline_cache"] = imported
		result["note"] = "Проверена приватная копия исходников с разовым импортом известных публичных SQLite Go модулей, проверенных по h1 manifest. Интернет и прямой доступ к host cache отключены; произвольные пакеты не поддерживаются."
	}
	if isTest {
		result["passed_tests"] = testCount
	}
	if e == nil && q.Output != "" {
		if ctx.Err() != nil {
			e = ctx.Err()
			code = -1
		} else {
			var artifact map[string]any
			artifact, e = exportProjectBinary(root, base, q.Output)
			if e == nil {
				result["artifact"] = artifact
			} else {
				code = -1
			}
		}
		result["exit_code"] = code
	}
	report, _ := json.Marshal(result)
	if e != nil {
		return string(report), code, fmt.Errorf("Проверка проекта не пройдена: %w", e)
	}
	return string(report), code, nil
}

// A test process exiting zero with no collected tests is not verification.
// Go's -json records pass events separately from arbitrary stdout of tests.
// Python and Node use their built-in runner summaries; no claim is made when
// output was truncated or all tests were skipped.
func verifiedProjectTestCount(q projectCheckRequest, out string) (int, bool, string) {
	if q.Program == "go" && len(q.Args) > 0 && q.Args[0] == "test" {
		count := 0
		logs := strings.Builder{}
		for _, line := range strings.Split(out, "\n") {
			var event struct{ Action, Test, Output string }
			if json.Unmarshal([]byte(line), &event) != nil {
				if line != "" {
					logs.WriteString(line + "\n")
				}
				continue
			}
			if event.Action == "pass" && event.Test != "" {
				count++
			}
			if event.Output != "" {
				logs.WriteString(event.Output)
			}
		}
		return count, true, logs.String()
	}
	if q.Program == "python3" {
		count := parseRunnerCount(out, `(?m)^Ran ([0-9]+) tests? in `)
		skipped := parseRunnerCount(out, `(?m)^OK \(skipped=([0-9]+)\)`)
		return max(0, count-skipped), true, out
	}
	if q.Program == "node" {
		return parseRunnerCount(out, `(?m)^[#ℹ ]*pass ([0-9]+)\s*$`), true, out
	}
	return 0, false, out
}
func parseRunnerCount(out, pattern string) int {
	m := regexp.MustCompile(pattern).FindStringSubmatch(out)
	if len(m) != 2 {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// Save only a newly compiled single Mach-O executable. No overwrite, no
// shell launch, no arbitrary copying of files from a project or outside it.
func exportProjectBinary(root *os.Root, base, target string) (map[string]any, error) {
	scratch, e := os.OpenRoot(base)
	if e != nil {
		return nil, e
	}
	defer scratch.Close()
	b, e := readBounded(scratch, "compiled/service", 96<<20)
	if e != nil {
		return nil, e
	}
	m, e := macho.NewFile(bytes.NewReader(b))
	if e != nil {
		return nil, errors.New("Сборка не создала исполняемый Mach-O файл")
	}
	defer m.Close()
	if m.Type != macho.TypeExec {
		return nil, errors.New("Выгрузка возможна только для Go main package")
	}
	if scoped(root, target) != nil || target == "." {
		return nil, refused
	}
	if _, e = root.Lstat(target); !os.IsNotExist(e) {
		return nil, errors.New("Назначение уже существует; перезапись запрещена")
	}
	if e = root.MkdirAll(filepath.Dir(target), 0700); e != nil {
		return nil, e
	}
	tmp := "las-artifact-" + secret()
	f, e := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if e != nil {
		return nil, e
	}
	defer root.Remove(tmp)
	n, e := f.Write(b)
	ce := f.Close()
	if e != nil {
		return nil, e
	}
	if ce != nil {
		return nil, ce
	}
	if n != len(b) {
		return nil, io.ErrShortWrite
	}
	// Atomic create without replacing an existing target, including concurrent edits.
	if e = root.Link(tmp, target); e != nil {
		return nil, e
	}
	digest := sha256.Sum256(b)
	return map[string]any{"path": target, "bytes": len(b), "sha256": hex.EncodeToString(digest[:]), "format": "Mach-O executable", "executed": false}, nil
}

// Select real, absolute binaries from known system/toolchain directories. Never
// execute a workspace PATH entry or a binary inside the user's home directory.
func trustedProjectExecutable(program string) (string, error) {
	names := []string{}
	if program == "git" {
		names = append(names, "/Library/Developer/CommandLineTools/usr/bin/git", "/usr/bin/git")
	}
	if p, e := exec.LookPath(program); e == nil {
		names = append(names, p)
	}
	for _, p := range names {
		real, e := filepath.EvalSymlinks(p)
		if e != nil || !filepath.IsAbs(real) {
			continue
		}
		st, e := os.Stat(real)
		if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
			continue
		}
		for _, prefix := range []string{"/usr/bin/", "/bin/", "/opt/homebrew/Cellar/", "/usr/local/Cellar/", "/usr/local/bin/", "/Library/Developer/CommandLineTools/", "/Applications/Xcode.app/Contents/Developer/"} {
			if strings.HasPrefix(real, prefix) {
				return real, nil
			}
		}
	}
	return "", fmt.Errorf("Не найден доверенный системный инструмент %s", program)
}
func projectEnvironment(base, bin string) []string {
	dir := filepath.Dir(bin)
	return []string{"HOME=" + filepath.Join(base, "home"), "TMPDIR=" + filepath.Join(base, "tmp"), "TMP=" + filepath.Join(base, "tmp"), "TEMP=" + filepath.Join(base, "tmp"), "PATH=" + dir + ":/usr/bin:/bin", "LANG=C.UTF-8", "LC_ALL=C", "GOCACHE=" + filepath.Join(base, "gocache"), "GOMODCACHE=" + filepath.Join(base, "gomodcache"), "GOPATH=" + filepath.Join(base, "gopath"), "GOENV=off", "GOTELEMETRY=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOVCS=*:off", "GOWORK=off", "CGO_ENABLED=0", "GOMAXPROCS=2", "PYTHONNOUSERSITE=1", "OPENSSL_CONF=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_DISCOVERY_ACROSS_FILESYSTEM=0", "GIT_NO_REPLACE_OBJECTS=1"}
}

type gitInspectRequest struct {
	Action string `json:"action"`
	Path   string `json:"path,omitempty"`
}

func parseGitInspect(root *os.Root, raw json.RawMessage) (gitInspectRequest, error) {
	var q gitInspectRequest
	if err := decodeStrictAgentArgs(raw, &q); err != nil {
		return q, err
	}
	if root == nil {
		return q, refused
	}
	st, e := root.Lstat(".git")
	if e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return q, errors.New("Выберите корневую папку локального Git-репозитория (не внешнюю worktree)")
	}
	if q.Action != "status" && q.Action != "log" && q.Action != "diff" {
		return q, errors.New("Доступны только Git status/log/diff; commit, checkout, push и fetch запрещены")
	}
	if q.Action == "diff" {
		if q.Path == "" || q.Path == "." || scoped(root, q.Path) != nil {
			return q, refused
		}
		if _, e = readText(root, q.Path); e != nil {
			return q, e
		}
	} else if q.Path != "" {
		return q, refused
	}
	return q, nil
}
func gitInspectArgs(q gitInspectRequest) []string {
	a := []string{"--no-pager", "--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false", "-c", "core.preloadindex=false"}
	switch q.Action {
	case "status":
		return append(a, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignore-submodules=all")
	case "diff":
		return append(a, "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--", q.Path)
	default:
		return append(a, "log", "-n", "10", "--format=%h %s", "--no-decorate", "--no-show-signature")
	}
}
func runGitInspect(ctx context.Context, root *os.Root, raw json.RawMessage) (string, int, error) {
	q, e := parseGitInspect(root, raw)
	if e != nil {
		return "", -1, e
	}
	if runtime.GOOS != "darwin" {
		return "", -1, errors.New("Защищённый Git просмотр пока доступен только на macOS")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	base, e := os.MkdirTemp("", "las-git-inspect-")
	if e != nil {
		return "", -1, e
	}
	defer os.RemoveAll(base)
	base, e = filepath.EvalSymlinks(base)
	if e != nil {
		return "", -1, e
	}
	for _, p := range []string{"home", "tmp"} {
		if e = os.Mkdir(filepath.Join(base, p), 0700); e != nil {
			return "", -1, e
		}
	}
	bin, e := trustedProjectExecutable("git")
	if e != nil {
		return "", -1, e
	}
	real, e := filepath.EvalSymlinks(root.Name())
	if e != nil || real != root.Name() {
		return "", -1, refused
	}
	before, e := root.Stat(".")
	after, er := os.Stat(real)
	if e != nil || er != nil || !os.SameFile(before, after) {
		return "", -1, refused
	}
	env := append(projectEnvironment(base, bin), "GIT_DIR="+filepath.Join(real, ".git"), "GIT_WORK_TREE="+real)
	out, code, e := runProjectSandbox(ctx, base, real, real, bin, gitInspectArgs(q), env)
	if privateData.MatchString(out) {
		return "", -1, errors.New("Git вывод скрыт: обнаружены потенциальные секреты")
	}
	// With -z porcelain paths are unescaped and separated unambiguously.
	if q.Action == "status" {
		entries := strings.Split(out, "\x00")
		rows := []string{}
		for i := 0; i < len(entries)-1; i++ {
			line := entries[i]
			if len(line) < 4 || line[2] != ' ' {
				continue
			}
			status, path := line[:2], line[3:]
			valid := func(p string) bool {
				p = strings.TrimSuffix(p, "/")
				return p != "" && scoped(root, p) == nil && !strings.ContainsAny(p, "\r\n\t")
			}
			if strings.ContainsAny(status, "RC") {
				if i+1 >= len(entries)-1 {
					break
				}
				old := entries[i+1]
				i++
				if valid(path) && valid(old) {
					rows = append(rows, status+" "+old+" -> "+path)
				}
				continue
			}
			if valid(path) {
				rows = append(rows, status+" "+path)
			}
		}
		out = strings.Join(rows, "\n")
	}
	if e != nil {
		return "", code, e
	}
	return out, code, nil
}
