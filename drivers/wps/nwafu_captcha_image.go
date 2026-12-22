package wps

// Native YOLO image-captcha integration for the legacy NWAFU CAS
// captchaSwitch=1 mode. When checkNeedCaptcha says a captcha is required and
// the login page's captchaSwitch is "1", the login flow fetches the 80x30 JPEG
// from getCaptcha.htl on the same CAS session, writes it to a private temp
// file, and runs the offline native ONNX Runtime helper (YOLO11n) once with
// `--json --provider auto`. The process exits after inference, so the ONNX
// session and model weights are unloaded with it. No Python is needed for the
// bundled native executable.
//
// The helper path is resolved from (in order):
//  1. the optional Addition field nwafu_captcha_yolo_cmd,
//  2. NWAFU_CAPTCHA_YOLO_CMD (or OPENLIST_NWAFU_YOLO),
//  3. tools/captcha-yolo/bin/nwafu-captcha-yolo.exe, then the .cmd wrapper,
//     next to the OpenList executable or under the working directory.
//
// Environment:
//
//	NWAFU_CAPTCHA_IMAGE=off|0|false|no|disabled  disable image-captcha solving (default on)
//	NWAFU_CAPTCHA_YOLO_CMD=...                  helper .exe/.cmd/.bat (or .py) path
//	NWAFU_CAPTCHA_YOLO_PROVIDER=auto|cpu|dml|cuda|winml  ONNX Runtime provider (default auto)
//	NWAFU_CAPTCHA_YOLO_MODEL=...                inherited by the native helper
//	NWAFU_CAPTCHA_MAX_ATTEMPTS=1..10            outer password/captcha retry budget (default 3)

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	nwafuCaptchaImageEnv             = "NWAFU_CAPTCHA_IMAGE"
	nwafuCaptchaYoloCmdEnv           = "NWAFU_CAPTCHA_YOLO_CMD"
	nwafuCaptchaYoloCmdLegacyEnv     = "OPENLIST_NWAFU_YOLO"
	nwafuCaptchaYoloProviderEnv      = "NWAFU_CAPTCHA_YOLO_PROVIDER"
	nwafuCaptchaYoloPythonEnv        = "NWAFU_CAPTCHA_YOLO_PYTHON"
	nwafuCaptchaImageDefaultProvider = "auto"
	nwafuCaptchaImageHelperDir       = "tools/captcha-yolo/bin"
	nwafuCaptchaImageAnswerLen       = 4
)

var (
	nwafuCaptchaSwitchRE = regexp.MustCompile(`captchaSwitch\s*=\s*["']?(\d+)`)

	// nwafuCaptchaImageHelperTimeout bounds one helper invocation. The native
	// helper's cold start is well under a second on CPU; the extra headroom
	// covers a slow first DirectML/CUDA provider attempt.
	nwafuCaptchaImageHelperTimeout = 30 * time.Second
	nwafuCaptchaImageStdoutLimit   = int64(1 << 20)
	nwafuCaptchaImageStderrLimit   = int64(8 << 10)

	// Replaceable in tests so helper auto-discovery can be exercised without
	// creating files next to the test binary.
	nwafuExecutablePath = os.Executable
	nwafuWorkingDir     = os.Getwd
	nwafuImageHelperRun = nwafuRunImageCaptchaHelper
)

// nwafuImageCaptchaConfig controls captchaSwitch=1 image-captcha solving.
type nwafuImageCaptchaConfig struct {
	Solve    bool
	Helper   string
	Provider string
}

func nwafuImageCaptchaConfigFromEnv() nwafuImageCaptchaConfig {
	cfg := nwafuImageCaptchaConfig{
		Solve:    true,
		Provider: nwafuCaptchaImageDefaultProvider,
	}
	if raw, ok := os.LookupEnv(nwafuCaptchaImageEnv); ok {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "off", "0", "false", "no", "disabled":
			cfg.Solve = false
		}
	}
	cfg.Helper = strings.TrimSpace(os.Getenv(nwafuCaptchaYoloCmdEnv))
	if cfg.Helper == "" {
		cfg.Helper = strings.TrimSpace(os.Getenv(nwafuCaptchaYoloCmdLegacyEnv))
	}
	if provider := strings.ToLower(strings.TrimSpace(os.Getenv(nwafuCaptchaYoloProviderEnv))); provider != "" {
		cfg.Provider = provider
	}
	return cfg
}

// nwafuParseCaptchaSwitch reads the CAS login page's captchaSwitch value. The
// page declares `var captchaSwitch = "2"` for the slider flow and "1" for the
// legacy 4-character image captcha. A missing or malformed value defaults to
// the slider flow, matching the Java/Rust SDKs.
func nwafuParseCaptchaSwitch(html string) int {
	match := nwafuCaptchaSwitchRE.FindStringSubmatch(html)
	if len(match) == 2 {
		if value, err := strconv.Atoi(match[1]); err == nil {
			return value
		}
	}
	return 2
}

func nwafuImageCaptchaAnswer(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if len([]rune(value)) != nwafuCaptchaImageAnswerLen {
		return "", false
	}
	for _, r := range value {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return "", false
		}
	}
	return value, true
}

// nwafuResolveImageCaptchaHelper returns an existing helper path. Explicit
// paths (Addition field, then NWAFU_CAPTCHA_YOLO_CMD/OPENLIST_NWAFU_YOLO) win;
// otherwise only the OpenList executable directory and the current working
// directory are searched (no parent walk, limiting untrusted working dirs).
func nwafuResolveImageCaptchaHelper(explicit string) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit == "" {
		explicit = strings.TrimSpace(os.Getenv(nwafuCaptchaYoloCmdEnv))
	}
	if explicit == "" {
		explicit = strings.TrimSpace(os.Getenv(nwafuCaptchaYoloCmdLegacyEnv))
	}
	if explicit != "" {
		path, err := filepath.Abs(explicit)
		if err != nil {
			return "", fmt.Errorf("resolve NWAFU image-captcha helper %q: %w", explicit, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("NWAFU image-captcha helper %q is not accessible: %w", path, err)
		}
		if info.IsDir() {
			for _, name := range nwafuImageHelperNames() {
				candidate := filepath.Join(path, name)
				if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
					return candidate, nil
				}
			}
			return "", fmt.Errorf("NWAFU image-captcha helper directory %q contains no %s", path, strings.Join(nwafuImageHelperNames(), " or "))
		}
		return path, nil
	}

	var roots []string
	if exe, err := nwafuExecutablePath(); err == nil && strings.TrimSpace(exe) != "" {
		roots = append(roots, filepath.Dir(exe))
	}
	if wd, err := nwafuWorkingDir(); err == nil && strings.TrimSpace(wd) != "" {
		roots = append(roots, wd)
	}
	seen := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		root = filepath.Clean(root)
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		for _, name := range nwafuImageHelperNames() {
			candidate := filepath.Join(root, filepath.FromSlash(nwafuCaptchaImageHelperDir), name)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("NWAFU image-captcha helper not found: set nwafu_captcha_yolo_cmd or NWAFU_CAPTCHA_YOLO_CMD, or place %s/nwafu-captcha-yolo.exe beside the OpenList executable or under the working directory", nwafuCaptchaImageHelperDir)
}

func nwafuImageHelperNames() []string {
	if os.PathSeparator == '\\' {
		return []string{"nwafu-captcha-yolo.exe", "nwafu-captcha-yolo.cmd", "nwafu-captcha-yolo.bat"}
	}
	return []string{"nwafu-captcha-yolo", "nwafu-captcha-yolo.sh"}
}

func nwafuImageCaptchaProvider(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return nwafuCaptchaImageDefaultProvider, nil
	}
	switch value {
	case "auto", "cpu", "dml", "cuda", "winml":
		return value, nil
	default:
		return "", fmt.Errorf("invalid NWAFU_CAPTCHA_YOLO_PROVIDER %q (expected auto|cpu|dml|cuda|winml)", value)
	}
}

// nwafuFetchImageCaptcha downloads a fresh captcha JPEG on the current CAS
// session. The response must be a non-trivial JPEG; HTML error/login pages are
// rejected before anything is written to disk.
func nwafuFetchImageCaptcha(ctx context.Context, sess *nwafuSession, authBase, referer string) ([]byte, error) {
	resp, err := sess.do(ctx, http.MethodGet, authBase+"/authserver/getCaptcha.htl", nwafuRequestOptions{headers: map[string]string{
		"Referer":          referer,
		"X-Requested-With": "XMLHttpRequest",
		"Accept":           "image/*",
	}})
	if err != nil {
		return nil, fmt.Errorf("fetch NWAFU CAS image captcha: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("NWAFU CAS getCaptcha failed (HTTP %d): %s", resp.StatusCode, nwafuBodySnippet(resp.Body))
	}
	if len(resp.Body) <= 100 || !bytes.HasPrefix(resp.Body, []byte{0xFF, 0xD8}) {
		return nil, fmt.Errorf("NWAFU CAS getCaptcha did not return a JPEG (%d bytes)", len(resp.Body))
	}
	return resp.Body, nil
}

// nwafuSolveImageCaptcha fetches and recognizes one fresh image captcha. The
// returned 4-character answer is submitted as the password form's `captcha`
// field. Helper failures are non-retryable: the caller's bounded password loop
// handles captcha rejection/retry without multiplying helper invocations.
func nwafuSolveImageCaptcha(ctx context.Context, sess *nwafuSession, authBase string, cfg nwafuImageCaptchaConfig, explicitHelper, referer string, trace bool) (string, error) {
	if !cfg.Solve {
		return "", nwafuErrorf("cas-captcha", false, "NWAFU CAS requires an image captcha (captchaSwitch=1) but automatic solving is disabled (unset NWAFU_CAPTCHA_IMAGE or set it to on)")
	}
	provider, err := nwafuImageCaptchaProvider(cfg.Provider)
	if err != nil {
		return "", nwafuErrorf("cas-captcha", false, "%v", err)
	}
	explicit := strings.TrimSpace(explicitHelper)
	if explicit == "" {
		explicit = cfg.Helper
	}
	helper, err := nwafuResolveImageCaptchaHelper(explicit)
	if err != nil {
		return "", nwafuErrorf("cas-captcha", false, "%v", err)
	}

	image, err := nwafuFetchImageCaptcha(ctx, sess, authBase, referer)
	if err != nil {
		return "", nwafuErrorf("cas-captcha", false, "%v", err)
	}
	tmpPath, cleanup, err := nwafuWriteImageCaptchaTemp(image)
	if err != nil {
		return "", nwafuErrorf("cas-captcha", false, "write NWAFU image captcha temp file: %v", err)
	}
	defer cleanup()

	result, err := nwafuImageHelperRun(ctx, helper, tmpPath, provider)
	if err != nil {
		return "", nwafuErrorf("cas-captcha", false, "NWAFU image-captcha helper failed: %v", err)
	}
	answer, ok := nwafuImageCaptchaAnswer(result.Text)
	if !ok {
		return "", nwafuErrorf("cas-captcha", false, "NWAFU image-captcha helper returned an invalid answer: %q (want 4 ASCII alphanumeric characters)", result.Text)
	}
	if trace {
		// Captcha text/confidence is protocol diagnostics, never credentials.
		nwafuCaptchaTracef(nwafuCaptchaConfig{Trace: true},
			"image captcha recognized: %s (confidence %.3f, provider=%s, requested=%s, fallback=%q)",
			answer, result.Confidence, result.ProviderUsed, result.ProviderRequested, result.FallbackReason)
	}
	return answer, nil
}

func nwafuWriteImageCaptchaTemp(image []byte) (string, func(), error) {
	f, err := os.CreateTemp("", "nwafu-captcha-image-*.jpg")
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	_ = f.Chmod(0o600)
	if _, err := f.Write(image); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

// nwafuImageHelperResult is the subset of the native helper's JSON contract
// needed by the login flow. The native helper also reports memory/unload and
// provider diagnostics; they are intentionally not logged unless trace is on.
type nwafuImageHelperResult struct {
	Text              string  `json:"text"`
	Confidence        float64 `json:"confidence"`
	ProviderUsed      string  `json:"provider_used"`
	ProviderRequested string  `json:"provider_requested"`
	FallbackReason    string  `json:"fallback_reason"`
}

type nwafuCappedBuffer struct {
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func (b *nwafuCappedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - int64(b.buf.Len())
	if remaining > 0 {
		if int64(len(p)) > remaining {
			_, _ = b.buf.Write(p[:remaining])
			b.truncated = true
		} else {
			_, _ = b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func nwafuRunImageCaptchaHelper(ctx context.Context, helper, imagePath, provider string) (*nwafuImageHelperResult, error) {
	if nwafuCaptchaImageHelperTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, nwafuCaptchaImageHelperTimeout)
		defer cancel()
	}
	cmd, err := nwafuImageHelperCommand(ctx, helper, imagePath, provider)
	if err != nil {
		return nil, err
	}
	// The helper must never inherit inherited stdin from the OpenList process.
	cmd.Stdin = nil
	stdout := &nwafuCappedBuffer{limit: nwafuCaptchaImageStdoutLimit}
	stderr := &nwafuCappedBuffer{limit: nwafuCaptchaImageStderrLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	runErr := cmd.Run()
	if runErr != nil {
		detail := strings.TrimSpace(stderr.buf.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.buf.String())
		}
		if len(detail) > 500 {
			detail = detail[:500] + "..."
		}
		if detail != "" {
			return nil, fmt.Errorf("run %q: %w: %s", helper, runErr, detail)
		}
		return nil, fmt.Errorf("run %q: %w", helper, runErr)
	}
	if stdout.truncated {
		return nil, fmt.Errorf("NWAFU image-captcha helper output exceeded %d bytes", nwafuCaptchaImageStdoutLimit)
	}
	var result nwafuImageHelperResult
	if err := json.Unmarshal(bytes.TrimSpace(stdout.buf.Bytes()), &result); err != nil {
		return nil, fmt.Errorf("decode NWAFU image-captcha helper JSON: %w", err)
	}
	if strings.TrimSpace(result.Text) == "" {
		return nil, fmt.Errorf("NWAFU image-captcha helper JSON is missing text")
	}
	return &result, nil
}

func nwafuImageHelperCommand(ctx context.Context, helper, imagePath, provider string) (*exec.Cmd, error) {
	lower := strings.ToLower(helper)
	if strings.HasSuffix(lower, ".py") {
		python := strings.TrimSpace(os.Getenv(nwafuCaptchaYoloPythonEnv))
		if python == "" {
			python = "python"
		}
		return exec.CommandContext(ctx, python, helper, imagePath, "--json", "--provider", provider), nil
	}
	return nwafuImageHelperCommandForOS(ctx, helper, imagePath, provider)
}
