//go:build !windows

package wps

import (
	"context"
	"os/exec"
)

// nwafuImageHelperCommandForOS runs the (executable) helper directly on Unix.
// The bundled native executable is Windows-only; Unix tests and deployments
// can point nwafu_captcha_yolo_cmd at an executable wrapper/helper with the
// same CLI contract.
func nwafuImageHelperCommandForOS(ctx context.Context, helper, imagePath, provider string) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, helper, imagePath, "--json", "--provider", provider), nil
}
