//go:build windows

package wps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// wpsEmailConfigureProcessTree is a no-op on Windows: the helper is started as
// a normal child and killed together with its descendants via taskkill /T.
func wpsEmailConfigureProcessTree(*exec.Cmd) {}

// wpsEmailKillProcessTree terminates the helper and every descendant it
// started (cmd.exe -> node.exe -> Chrome/Edge). taskkill /T walks the child
// tree; Process.Kill is only a fallback for environments where taskkill is
// unavailable or the process has already exited.
func wpsEmailKillProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	pid := cmd.Process.Pid
	killCtx, cancel := context.WithTimeout(context.Background(), wpsEmailProcessKillTimeout)
	defer cancel()
	killer := exec.CommandContext(killCtx, "taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	killer.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, killErr := killer.CombinedOutput()
	if killErr == nil {
		return nil
	}
	// taskkill exits 128 when the process already ended; Process.Kill then
	// returns ErrProcessDone. Treat both as a successful cleanup.
	directErr := cmd.Process.Kill()
	if directErr == nil || errors.Is(directErr, os.ErrProcessDone) {
		return nil
	}
	detail := strings.TrimSpace(string(out))
	if len(detail) > 240 {
		detail = detail[len(detail)-240:]
	}
	if detail != "" {
		return fmt.Errorf("kill helper process tree via taskkill: %v (%s); direct kill: %w", killErr, detail, directErr)
	}
	return fmt.Errorf("kill helper process tree via taskkill: %v; direct kill: %w", killErr, directErr)
}

// wpsEmailCmdCommand builds a cmd.exe /d /s /c invocation for .cmd/.bat
// helpers using an explicit command line. With /s, cmd.exe strips the first and
// last quote of the command string, so the helper path and every argument are
// quoted inside an outer pair of quotes; paths containing spaces then survive
// /s /c quote processing.
func wpsEmailCmdCommand(ctx context.Context, helper string, args []string) *exec.Cmd {
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = "cmd.exe"
	}
	var line strings.Builder
	line.WriteString(`"` + comspec + `" /d /s /c ""` + helper + `"`)
	for _, arg := range args {
		line.WriteByte(' ')
		if arg == "" || strings.ContainsAny(arg, " \t\"") {
			line.WriteString(`"` + strings.ReplaceAll(arg, `"`, `""`) + `"`)
		} else {
			line.WriteString(arg)
		}
	}
	line.WriteString(`""`)
	cmd := exec.CommandContext(ctx, comspec)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CmdLine: line.String()}
	return cmd
}
