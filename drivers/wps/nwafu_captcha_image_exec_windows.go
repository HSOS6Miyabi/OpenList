//go:build windows

package wps

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// nwafuImageHelperCommandForOS runs native .exe helpers directly. Batch
// wrappers (.cmd/.bat) are handed to cmd.exe with an explicit /d /s /c command
// line, quoted for cmd's own rules (Go's default Windows escaping follows the
// C runtime convention and mangles nested quotes for cmd). The helper is
// always one-shot; its own process exit is what unloads the ONNX session.
func nwafuImageHelperCommandForOS(ctx context.Context, helper, imagePath, provider string) (*exec.Cmd, error) {
	lower := strings.ToLower(helper)
	if !strings.HasSuffix(lower, ".cmd") && !strings.HasSuffix(lower, ".bat") {
		return exec.CommandContext(ctx, helper, imagePath, "--json", "--provider", provider), nil
	}
	comspec := strings.TrimSpace(os.Getenv("ComSpec"))
	if comspec == "" {
		comspec = "cmd.exe"
	}
	cmd := exec.CommandContext(ctx, comspec)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: nwafuCmdCommandLine(comspec, helper, imagePath, provider),
		// Batch wrappers are console programs; avoid flashing a console window
		// when OpenList runs headless or from a GUI.
		HideWindow: true,
	}
	return cmd, nil
}

func nwafuCmdCommandLine(comspec, helper, imagePath, provider string) string {
	quote := func(value string) string { return `"` + value + `"` }
	// cmd.exe /S strips the first and last quote of the /C remainder, leaving
	// the quoted helper, image path and provider as separate argv tokens.
	// Do not C-double-quote the inner quotes here: cmd.exe does not use the
	// C runtime escaping convention.
	inner := quote(helper) + " " + quote(imagePath) + " --json --provider " + quote(provider)
	return quote(comspec) + ` /d /s /c "` + inner + `"`
}
