//go:build !windows

package wps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// wpsEmailConfigureProcessTree puts the helper in its own process group so a
// cancellation can terminate node and every browser child with one signal.
func wpsEmailConfigureProcessTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// wpsEmailKillProcessTree sends SIGKILL to the helper's process group, then
// falls back to killing the direct child. ESRCH/ErrProcessDone mean the
// process (or group) already exited.
func wpsEmailKillProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	groupErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	directErr := cmd.Process.Kill()
	if directErr == nil || errors.Is(directErr, os.ErrProcessDone) || groupErr == nil || errors.Is(groupErr, syscall.ESRCH) {
		return nil
	}
	return fmt.Errorf("kill helper process group: %v; direct kill: %w", groupErr, directErr)
}

// wpsEmailCmdCommand is only meaningful on Windows; elsewhere a .cmd/.bat
// path is executed directly (it is assumed to be a script with a shebang).
func wpsEmailCmdCommand(ctx context.Context, helper string, args []string) *exec.Cmd {
	return exec.CommandContext(ctx, helper, args...)
}
