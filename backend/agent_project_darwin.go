package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// macOS Seatbelt denies network, Mach service lookups, writes outside the
// private scratch directory, reads outside source/system/toolchain locations,
// and arbitrary process operations. Do not silently fall back to unsandboxed
// execution if sandbox-exec is absent or initialization fails.
func agentSandboxProfile(base, readOnly, bin string) string {
	paths := []string{"/usr/bin", "/bin", "/usr/lib", "/usr/share", "/System/Library", "/System/Volumes/Preboot/Cryptexes/OS", "/System/Cryptexes/OS", "/Library/Apple/System/Library", "/Library/Developer/CommandLineTools", "/Applications/Xcode.app/Contents/Developer", "/opt/homebrew/Cellar", "/opt/homebrew/lib", "/usr/local/Cellar", "/usr/local/bin", "/usr/local/lib", base}
	clauses := []string{}
	for _, p := range paths {
		clauses = append(clauses, "(subpath "+strconv.Quote(p)+")")
	}
	execPaths := strings.Join(clauses, " ")
	read := execPaths
	proc := "(allow process-fork) (allow process-exec " + execPaths + ")"
	if readOnly != "" {
		read += " (subpath " + strconv.Quote(readOnly) + ")"
		proc = "(allow process-exec (literal " + strconv.Quote(bin) + "))"
	}
	return `(version 1) (deny default)
      (allow syscall*)
      ` + proc + `
      (allow file-read-metadata)
      (allow file-read* ` + read + ` (literal "/") (literal "/dev/null") (literal "/dev/zero") (literal "/dev/random") (literal "/dev/urandom") (literal "/private/etc/localtime") (literal "/private/etc/passwd") (literal "/private/etc/group") (literal "/private/etc/protocols") (literal "/private/etc/services"))
      (allow file-map-executable ` + execPaths + `)
      (allow file-write* (subpath ` + strconv.Quote(base) + `))
      (allow file-write-data (literal "/dev/null") (literal "/dev/zero"))
      (allow sysctl-read (sysctl-name-prefix "hw.") (sysctl-name-prefix "kern.os") (sysctl-name "kern.version") (sysctl-name "kern.clockrate") (sysctl-name "kern.hostname") (sysctl-name "kern.boottime"))
      (allow mach-bootstrap)
      (deny network*)
      (deny syscall-unix (syscall-number SYS_setsid SYS_setpgid))`
}

func runProjectSandbox(ctx context.Context, base, cwd, readOnly, bin string, args, env []string) (string, int, error) {
	sb := "/usr/bin/sandbox-exec"
	if st, e := os.Stat(sb); e != nil || !st.Mode().IsRegular() {
		return "", -1, errors.New("macOS sandbox-exec недоступен; выполнение отклонено")
	}
	command := append([]string{"-p", agentSandboxProfile(base, readOnly, bin), bin}, args...)
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	c := exec.CommandContext(runCtx, sb, command...)
	c.Dir = cwd
	c.Env = env
	// Cancel the whole process group, including child compiler/test processes.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		if c.Process == nil {
			return os.ErrProcessDone
		}
		e := syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		if errors.Is(e, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return e
	}
	c.WaitDelay = 2 * time.Second
	defer func() {
		if c.Process != nil {
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		}
	}()
	buf := cappedBuffer{new(bytes.Buffer), 12000}
	c.Stdout = &buf
	c.Stderr = &buf
	e := c.Start()
	if e != nil {
		return buf.buf.String(), -1, e
	}
	done := make(chan struct{})
	resource := make(chan string, 1)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if problem := projectResourceProblem(runCtx, c.Process.Pid, base); problem != "" {
					resource <- problem
					stop()
					return
				}
			}
		}
	}()
	e = c.Wait()
	close(done)
	out := buf.buf.String()
	select {
	case reason := <-resource:
		return out, -1, errors.New(reason)
	default:
	}
	if ctx.Err() != nil {
		return out, -1, ctx.Err()
	}
	if e != nil {
		code := -1
		var exit *exec.ExitError
		if errors.As(e, &exit) {
			code = exit.ExitCode()
		}
		return out, code, fmt.Errorf("изоляция/команда завершилась с ошибкой (код %d)", code)
	}
	return out, 0, nil
}

// Supplement the OS sandbox's file/network protection with a periodic guard
// for runaway compiler/test processes and scratch growth. It is not a hard
// per-process OS quota; the group deadline is always enforced independently.
func projectResourceProblem(ctx context.Context, pgid int, base string) string {
	q, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if raw, e := exec.CommandContext(q, "/bin/ps", "-axo", "pgid=,rss=").Output(); e == nil {
		count := 0
		rss := int64(0)
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) != 2 {
				continue
			}
			gid, e := strconv.Atoi(f[0])
			if e != nil || gid != pgid {
				continue
			}
			k, e := strconv.ParseInt(f[1], 10, 64)
			if e == nil {
				rss += k
			}
			count++
		}
		if count > 64 || rss > 2*1024*1024 {
			return "Остановка проверки: превышен защитный предел процессов/примерно 2 ГиБ RSS"
		}
	}
	var total int64
	var count int
	limit := false
	_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		count++
		if count > 24000 {
			limit = true
			return fs.SkipAll
		}
		if !d.IsDir() && d.Type().IsRegular() {
			if st, e := d.Info(); e == nil {
				total += st.Size()
			}
		}
		if total > 768<<20 {
			limit = true
			return fs.SkipAll
		}
		return nil
	})
	if limit {
		return "Остановка проверки: слишком много временных файлов или больше 768 МиБ данных"
	}
	return ""
}
