package main

import (
	"context"
	"errors"
)

// No host-code execution fallback: an isolated Windows runner must be added
// before project scripts can be run on Windows. The existing bounded syntax
// check remains available through run_command, independently of this tool.
func runProjectSandbox(ctx context.Context, base, cwd, readOnly, bin string, args, env []string) (string, int, error) {
	return "", -1, errors.New("Изолированный Windows runner пока не установлен; выполнение не разрешено")
}
