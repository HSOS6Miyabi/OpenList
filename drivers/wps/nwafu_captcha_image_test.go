package wps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// nwafuFakeHelperCall is one line of the fake YOLO helper's invocation log.
type nwafuFakeHelperCall struct {
	Args      []string `json:"args"`
	ImagePath string   `json:"image_path"`
	ImageLen  int      `json:"image_len"`
	JPEG      bool     `json:"jpeg"`
	Fetch     int      `json:"fetch"`
	Provider  string   `json:"provider"`
	JSONFlag  bool     `json:"json_flag"`
}

// TestNWAFUImageCaptchaFakeHelper is both a normal (skipped) test and the fake
// native helper process used by the switch=1 login tests. The tests write a
// tiny .cmd/.sh wrapper that re-executes this test binary with -test.run,
// appends the helper's arguments to NWAFU_TEST_IMAGE_HELPER_LOG and maps the
// image's embedded fetch marker to NWAFU_TEST_IMAGE_HELPER_RETURN (so the
// first image can deliberately get a wrong answer and the refreshed image the
// right one). This keeps the tests hermetic while exercising the real
// subprocess/exec/temp-file/JSON path.
func TestNWAFUImageCaptchaFakeHelper(t *testing.T) {
	if os.Getenv("NWAFU_TEST_IMAGE_HELPER") != "1" {
		t.Skip("only runs when invoked as the fake YOLO helper subprocess")
	}
	dash := -1
	for i, arg := range os.Args {
		if arg == "--" {
			dash = i
			break
		}
	}
	if dash < 0 || dash+1 >= len(os.Args) {
		fmt.Fprintln(os.Stderr, "fake helper: missing -- image arguments")
		os.Exit(2)
	}
	args := os.Args[dash+1:]
	var imagePath, provider string
	jsonFlag := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			jsonFlag = true
		case "--provider":
			if i+1 < len(args) {
				provider = args[i+1]
				i++
			}
		default:
			if imagePath == "" {
				imagePath = args[i]
			}
		}
	}
	record := nwafuFakeHelperCall{Args: args, ImagePath: imagePath, Provider: provider, JSONFlag: jsonFlag}
	image, readErr := os.ReadFile(imagePath)
	if readErr == nil {
		record.ImageLen = len(image)
		record.JPEG = len(image) > 100 && image[0] == 0xFF && image[1] == 0xD8
		if m := regexp.MustCompile(`NWAFU-MOCK-CAPTCHA-(\d+)`).FindSubmatch(image); len(m) == 2 {
			record.Fetch, _ = strconv.Atoi(string(m[1]))
		}
	}
	if logPath := os.Getenv("NWAFU_TEST_IMAGE_HELPER_LOG"); logPath != "" {
		if data, err := json.Marshal(record); err == nil {
			f, openErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if openErr == nil {
				_, _ = f.Write(append(data, '\n'))
				_ = f.Close()
			}
		}
	}
	if readErr != nil {
		fmt.Fprintf(os.Stderr, "fake helper: read image: %v\n", readErr)
		os.Exit(1)
	}
	switch os.Getenv("NWAFU_TEST_IMAGE_HELPER_MODE") {
	case "exit3":
		fmt.Fprintln(os.Stderr, "provider dml unavailable: No devices detected that match the filter criteria")
		os.Exit(3)
	case "badjson":
		fmt.Print("not-json")
		os.Exit(0)
	case "badanswer":
		fmt.Print(`{"text":"ab","confidence":0.1,"provider_used":"cpu","provider_requested":"auto"}`)
		os.Exit(0)
	}
	answers := strings.Split(os.Getenv("NWAFU_TEST_IMAGE_HELPER_RETURN"), ",")
	answer := ""
	if record.Fetch >= 1 && record.Fetch <= len(answers) {
		answer = strings.TrimSpace(answers[record.Fetch-1])
	}
	if answer == "" {
		answer = "aB3x"
	}
	out, _ := json.Marshal(map[string]interface{}{
		"text":               answer,
		"confidence":         0.97,
		"provider_used":      "cpu",
		"provider_requested": provider,
		"fallback_reason":    "",
	})
	fmt.Print(string(out))
	os.Exit(0)
}

// nwafuNewImageCaptchaFakeHelper writes a .cmd (Windows) or .sh wrapper around
// the test binary and returns the wrapper path plus the invocation log path.
func nwafuNewImageCaptchaFakeHelper(t *testing.T, returns string) (helper, logPath string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("test executable: %v", err)
	}
	dir := t.TempDir()
	// A space in the wrapper's path exercises cmd.exe quoting for .cmd helpers.
	helperDir := filepath.Join(dir, "native helper dir")
	if err := os.MkdirAll(helperDir, 0o755); err != nil {
		t.Fatalf("create helper dir: %v", err)
	}
	logPath = filepath.Join(dir, "helper-calls.jsonl")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatalf("create helper log: %v", err)
	}
	t.Setenv("NWAFU_TEST_IMAGE_HELPER", "1")
	t.Setenv("NWAFU_TEST_IMAGE_HELPER_LOG", logPath)
	t.Setenv("NWAFU_TEST_IMAGE_HELPER_RETURN", returns)
	t.Setenv("NWAFU_TEST_IMAGE_HELPER_MODE", "")
	if runtime.GOOS == "windows" {
		helper = filepath.Join(helperDir, "nwafu-fake-yolo.cmd")
		script := "@echo off\r\n\"" + exe + "\" -test.run=TestNWAFUImageCaptchaFakeHelper -- %*\r\nexit /b %ERRORLEVEL%\r\n"
		if err := os.WriteFile(helper, []byte(script), 0o600); err != nil {
			t.Fatalf("write fake helper wrapper: %v", err)
		}
		return helper, logPath
	}
	helper = filepath.Join(helperDir, "nwafu-fake-yolo.sh")
	quotedExe := "'" + strings.ReplaceAll(exe, "'", `'\''`) + "'"
	script := "#!/bin/sh\nexec " + quotedExe + " -test.run=TestNWAFUImageCaptchaFakeHelper -- \"$@\"\n"
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake helper wrapper: %v", err)
	}
	return helper, logPath
}

func nwafuReadFakeHelperCalls(t *testing.T, logPath string) []nwafuFakeHelperCall {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read fake helper log: %v", err)
	}
	var calls []nwafuFakeHelperCall
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var call nwafuFakeHelperCall
		if err := json.Unmarshal(line, &call); err != nil {
			t.Fatalf("decode fake helper log line %q: %v", line, err)
		}
		calls = append(calls, call)
	}
	return calls
}

func nwafuStubImageCaptchaEnv(t *testing.T) {
	t.Helper()
	t.Setenv(nwafuCaptchaImageEnv, "")
	t.Setenv(nwafuCaptchaYoloCmdEnv, "")
	t.Setenv(nwafuCaptchaYoloCmdLegacyEnv, "")
	t.Setenv(nwafuCaptchaYoloProviderEnv, "")
	t.Setenv(nwafuCaptchaForceEnv, "")
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "")
}

func TestNWAFUParseCaptchaSwitchAndAnswerValidation(t *testing.T) {
	cases := []struct {
		html string
		want int
	}{
		{`var captchaSwitch = "2";`, 2},
		{`var captchaSwitch = '1';`, 1},
		{`captchaSwitch=1`, 1},
		{`captchaSwitch = 2`, 2},
		{`<html><body>no switch</body></html>`, 2},
		{`captchaSwitch = "abc"`, 2},
		{nwafuMockCASLoginHTML, 2},
		{nwafuMockCASLoginHTMLWithSwitch("e1s1", nwafuMockSalt, "", "1"), 1},
	}
	for _, tc := range cases {
		if got := nwafuParseCaptchaSwitch(tc.html); got != tc.want {
			t.Errorf("nwafuParseCaptchaSwitch(%q) = %d, want %d", tc.html, got, tc.want)
		}
	}
	for _, good := range []string{"aB3x", "C9d2", "0000", " zZ09 "} {
		if _, ok := nwafuImageCaptchaAnswer(good); !ok {
			t.Errorf("nwafuImageCaptchaAnswer(%q) rejected a valid 4-char alphanumeric answer", good)
		}
	}
	for _, bad := range []string{"", "ab3", "ab3xx", "ab3?", "ab3中", "ab 3"} {
		if got, ok := nwafuImageCaptchaAnswer(bad); ok {
			t.Errorf("nwafuImageCaptchaAnswer(%q) = %q, want rejection", bad, got)
		}
	}
}

func TestNWAFUImageCaptchaConfigFromEnv(t *testing.T) {
	t.Setenv(nwafuCaptchaImageEnv, "")
	t.Setenv(nwafuCaptchaYoloCmdEnv, "")
	t.Setenv(nwafuCaptchaYoloCmdLegacyEnv, "")
	t.Setenv(nwafuCaptchaYoloProviderEnv, "")
	cfg := nwafuImageCaptchaConfigFromEnv()
	if !cfg.Solve || cfg.Provider != "auto" || cfg.Helper != "" {
		t.Fatalf("default image config = %+v, want solve/auto/no helper", cfg)
	}
	t.Setenv(nwafuCaptchaImageEnv, "off")
	if nwafuImageCaptchaConfigFromEnv().Solve {
		t.Error("NWAFU_CAPTCHA_IMAGE=off should disable image solving")
	}
	t.Setenv(nwafuCaptchaImageEnv, "on")
	if !nwafuImageCaptchaConfigFromEnv().Solve {
		t.Error("NWAFU_CAPTCHA_IMAGE=on should keep image solving enabled")
	}
	t.Setenv(nwafuCaptchaYoloProviderEnv, " CPU ")
	t.Setenv(nwafuCaptchaYoloCmdEnv, " C:/helper/nwafu-captcha-yolo.exe ")
	cfg = nwafuImageCaptchaConfigFromEnv()
	if cfg.Provider != "cpu" || cfg.Helper != "C:/helper/nwafu-captcha-yolo.exe" {
		t.Fatalf("image config = %+v, want cpu and helper path", cfg)
	}
	t.Setenv(nwafuCaptchaYoloCmdEnv, "")
	t.Setenv(nwafuCaptchaYoloCmdLegacyEnv, "C:/legacy/helper.exe")
	if got := nwafuImageCaptchaConfigFromEnv().Helper; got != "C:/legacy/helper.exe" {
		t.Fatalf("legacy env helper = %q", got)
	}
	for _, provider := range []string{"auto", "cpu", "dml", "cuda", "winml"} {
		if got, err := nwafuImageCaptchaProvider(provider); err != nil || got != provider {
			t.Errorf("nwafuImageCaptchaProvider(%q) = %q, %v", provider, got, err)
		}
	}
	if got, err := nwafuImageCaptchaProvider(""); err != nil || got != "auto" {
		t.Errorf("empty provider = %q, %v; want auto", got, err)
	}
	if _, err := nwafuImageCaptchaProvider("rocm"); err == nil || !strings.Contains(err.Error(), "invalid NWAFU_CAPTCHA_YOLO_PROVIDER") {
		t.Errorf("invalid provider error = %v", err)
	}
}

func TestNWAFUResolveImageCaptchaHelper(t *testing.T) {
	t.Setenv(nwafuCaptchaYoloCmdEnv, "")
	t.Setenv(nwafuCaptchaYoloCmdLegacyEnv, "")
	root := t.TempDir()
	exeDir := filepath.Join(root, "app")
	wdDir := filepath.Join(root, "work")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldExe, oldWD := nwafuExecutablePath, nwafuWorkingDir
	t.Cleanup(func() {
		nwafuExecutablePath, nwafuWorkingDir = oldExe, oldWD
	})
	nwafuExecutablePath = func() (string, error) { return filepath.Join(exeDir, "openlist.exe"), nil }
	nwafuWorkingDir = func() (string, error) { return wdDir, nil }
	helperName := nwafuImageHelperNames()[0]
	rel := filepath.FromSlash("tools/captcha-yolo/bin")

	if _, err := nwafuResolveImageCaptchaHelper(""); err == nil || !strings.Contains(err.Error(), "helper not found") {
		t.Fatalf("missing helper error = %v", err)
	}
	// Working directory fallback.
	wdHelper := filepath.Join(wdDir, rel, helperName)
	if err := os.MkdirAll(filepath.Dir(wdHelper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wdHelper, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := nwafuResolveImageCaptchaHelper(""); err != nil || got != wdHelper {
		t.Fatalf("cwd fallback = %q, %v; want %q", got, err, wdHelper)
	}
	// Executable directory is preferred over the working directory.
	exeHelper := filepath.Join(exeDir, rel, helperName)
	if err := os.MkdirAll(filepath.Dir(exeHelper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exeHelper, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := nwafuResolveImageCaptchaHelper(""); err != nil || got != exeHelper {
		t.Fatalf("exe-dir fallback = %q, %v; want %q", got, err, exeHelper)
	}
	// Environment path overrides auto-discovery; explicit path overrides env.
	envHelper := filepath.Join(root, "env-helper.exe")
	if err := os.WriteFile(envHelper, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(nwafuCaptchaYoloCmdEnv, envHelper)
	if got, err := nwafuResolveImageCaptchaHelper(""); err != nil || got != envHelper {
		t.Fatalf("env helper = %q, %v; want %q", got, err, envHelper)
	}
	explicitHelper := filepath.Join(root, "explicit-helper.exe")
	if err := os.WriteFile(explicitHelper, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := nwafuResolveImageCaptchaHelper(explicitHelper); err != nil || got != explicitHelper {
		t.Fatalf("explicit helper = %q, %v; want %q", got, err, explicitHelper)
	}
	helperDir := filepath.Join(root, "helper-dir")
	if err := os.MkdirAll(helperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirHelper := filepath.Join(helperDir, helperName)
	if err := os.WriteFile(dirHelper, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := nwafuResolveImageCaptchaHelper(helperDir); err != nil || got != dirHelper {
		t.Fatalf("helper directory = %q, %v; want %q", got, err, dirHelper)
	}
	if _, err := nwafuResolveImageCaptchaHelper(filepath.Join(root, "absent.exe")); err == nil {
		t.Fatal("missing explicit helper should fail")
	}
}

func TestNWAFULoginImageCaptchaSwitch1NativeHelper(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "aB3x")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaNeed = true
	})
	// Addition field wins over a broken env path; the native helper gets
	// --json --provider auto and is run once on a fresh JPEG.
	t.Setenv(nwafuCaptchaYoloCmdEnv, filepath.Join(t.TempDir(), "must-not-be-used.cmd"))
	addition := nwafuMockCreds()
	addition.NWAFUCaptchaYoloCmd = helper
	d := &Wps{Addition: addition}
	delay, err := d.nwafuLogin(context.Background())
	if err != nil {
		t.Fatalf("nwafuLogin with captchaSwitch=1 image captcha: %v", err)
	}
	if delay != 36*time.Hour {
		t.Fatalf("renewal delay = %s, want 36h", delay)
	}
	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("image-captcha login did not publish the WPS session: %q", d.cookieHeader())
	}
	if mock.passwordPosts != 1 || mock.totpSubmissions != 1 || mock.passportLogins != 1 {
		t.Fatalf("password=%d totp=%d passport=%d, want 1/1/1", mock.passwordPosts, mock.totpSubmissions, mock.passportLogins)
	}
	if mock.captchaChecks != 1 || mock.imageCaptchaFetches != 1 {
		t.Fatalf("checkNeedCaptcha calls=%d getCaptcha fetches=%d, want 1/1", mock.captchaChecks, mock.imageCaptchaFetches)
	}
	if mock.captchaToSliderCalls != 0 || mock.captchaChallenges != 0 || mock.captchaVerifies != 0 {
		t.Fatalf("slider endpoints were called in image mode: toSlider=%d open=%d verify=%d", mock.captchaToSliderCalls, mock.captchaChallenges, mock.captchaVerifies)
	}
	if len(mock.imageCaptchaValues) != 1 || mock.imageCaptchaValues[0] != "aB3x" {
		t.Fatalf("submitted captcha values = %v, want [aB3x]", mock.imageCaptchaValues)
	}
	if mock.imageCaptchaAcceptedAnswer != "aB3x" || mock.imageCaptchaAcceptedExec != "e1s1" || mock.imageCaptchaAcceptedSalt != nwafuMockSalt {
		t.Fatalf("accepted image captcha = (%q, %q, %q), want (aB3x, e1s1, %s)", mock.imageCaptchaAcceptedAnswer, mock.imageCaptchaAcceptedExec, mock.imageCaptchaAcceptedSalt, nwafuMockSalt)
	}
	getIdx := nwafuMockCallIndex(mock, "/authserver/getCaptcha.htl")
	postIdx := nwafuMockCallIndex(mock, "POST authserver.nwafu.edu.cn /authserver/login")
	if getIdx < 0 || postIdx < 0 || getIdx >= postIdx {
		t.Fatalf("getCaptcha index=%d password POST index=%d; want getCaptcha first", getIdx, postIdx)
	}
	calls := nwafuReadFakeHelperCalls(t, logPath)
	if len(calls) != 1 {
		t.Fatalf("helper invocations = %d, want exactly 1", len(calls))
	}
	call := calls[0]
	if !call.JSONFlag || call.Provider != "auto" {
		t.Fatalf("helper args = %v (json=%v provider=%q), want --json --provider auto", call.Args, call.JSONFlag, call.Provider)
	}
	if !call.JPEG || call.ImageLen <= 100 || call.Fetch != 1 {
		t.Fatalf("helper image = (jpeg=%v len=%d fetch=%d), want a fresh JPEG fetch 1", call.JPEG, call.ImageLen, call.Fetch)
	}
	if _, statErr := os.Stat(call.ImagePath); !os.IsNotExist(statErr) {
		t.Fatalf("captcha temp file %q was not removed (stat err=%v)", call.ImagePath, statErr)
	}
}

func TestNWAFULoginImageCaptchaWrongAnswerRetriesWithNewImage(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	// First image: helper prints the wrong text; refreshed image: right answer.
	helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "wR0n,C9d2")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaNeed = true
	})
	t.Setenv(nwafuCaptchaYoloCmdEnv, helper)
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("nwafuLogin should recover after a wrong first image answer: %v", err)
	}
	if mock.passwordPosts != 2 || mock.captchaChecks != 2 {
		t.Fatalf("password posts=%d checkNeedCaptcha calls=%d, want 2/2", mock.passwordPosts, mock.captchaChecks)
	}
	if mock.imageCaptchaFetches != 2 {
		t.Fatalf("getCaptcha fetches=%d, want 2 (a brand-new image after the 401)", mock.imageCaptchaFetches)
	}
	if len(mock.imageCaptchaValues) != 2 || mock.imageCaptchaValues[0] != "wR0n" || mock.imageCaptchaValues[1] != "C9d2" {
		t.Fatalf("submitted captcha values = %v, want [wR0n C9d2]", mock.imageCaptchaValues)
	}
	if len(mock.captchaPasswordTokens) != 2 || mock.captchaPasswordTokens[0] != "e1s1" || mock.captchaPasswordTokens[1] != "e2s2" {
		t.Fatalf("password POST executions = %v, want [e1s1 e2s2]", mock.captchaPasswordTokens)
	}
	if mock.imageCaptchaAcceptedAnswer != "C9d2" || mock.imageCaptchaAcceptedExec != "e2s2" || mock.imageCaptchaAcceptedSalt != "salt000000000001" {
		t.Fatalf("accepted image captcha = (%q, %q, %q), want (C9d2, e2s2, salt000000000001)", mock.imageCaptchaAcceptedAnswer, mock.imageCaptchaAcceptedExec, mock.imageCaptchaAcceptedSalt)
	}
	if mock.totpSubmissions != 1 || mock.passportLogins != 1 {
		t.Fatalf("totp=%d passport=%d, want 1/1", mock.totpSubmissions, mock.passportLogins)
	}
	if mock.captchaToSliderCalls != 0 || mock.captchaChallenges != 0 || mock.captchaVerifies != 0 {
		t.Fatalf("slider endpoints were called in image mode: %d/%d/%d", mock.captchaToSliderCalls, mock.captchaChallenges, mock.captchaVerifies)
	}
	calls := nwafuReadFakeHelperCalls(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("helper invocations = %d, want 2", len(calls))
	}
	if calls[0].Fetch != 1 || calls[1].Fetch != 2 || calls[0].ImagePath == calls[1].ImagePath {
		t.Fatalf("helper fetch/paths = (%d %q), (%d %q); want two different images", calls[0].Fetch, calls[0].ImagePath, calls[1].Fetch, calls[1].ImagePath)
	}
	for i, call := range calls {
		if !call.JPEG || !call.JSONFlag || call.Provider != "auto" {
			t.Fatalf("helper call %d = (jpeg=%v json=%v provider=%q), want JPEG/--json/auto", i, call.JPEG, call.JSONFlag, call.Provider)
		}
		if _, statErr := os.Stat(call.ImagePath); !os.IsNotExist(statErr) {
			t.Fatalf("captcha temp file %q was not removed", call.ImagePath)
		}
	}
}

func TestNWAFULoginImageCaptchaSolvesAfterDeferredCaptchaReject(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "aB3x")
	// checkNeedCaptcha initially says false; the first password POST is
	// rejected with a refreshed captchaSwitch=1 form, so the retry must parse
	// the refreshed page, fetch an image and solve it.
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaAfterFailure = true
	})
	t.Setenv(nwafuCaptchaYoloCmdEnv, helper)
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("nwafuLogin should recover on the refreshed switch=1 form: %v", err)
	}
	if mock.passwordPosts != 2 || mock.captchaChecks != 2 {
		t.Fatalf("password posts=%d checks=%d, want 2/2", mock.passwordPosts, mock.captchaChecks)
	}
	if mock.imageCaptchaFetches != 1 {
		t.Fatalf("getCaptcha fetches=%d, want 1", mock.imageCaptchaFetches)
	}
	if len(mock.imageCaptchaValues) != 2 || mock.imageCaptchaValues[0] != "" || mock.imageCaptchaValues[1] != "aB3x" {
		t.Fatalf("submitted captcha values = %v, want [\"\" aB3x]", mock.imageCaptchaValues)
	}
	if len(mock.captchaPasswordTokens) != 2 || mock.captchaPasswordTokens[0] != "e1s1" || mock.captchaPasswordTokens[1] != "e2s2" {
		t.Fatalf("password POST executions = %v, want [e1s1 e2s2]", mock.captchaPasswordTokens)
	}
	if mock.imageCaptchaAcceptedExec != "e2s2" || mock.imageCaptchaAcceptedSalt != "salt000000000001" {
		t.Fatalf("accepted refreshed tokens = (%q,%q), want (e2s2,salt000000000001)", mock.imageCaptchaAcceptedExec, mock.imageCaptchaAcceptedSalt)
	}
	if calls := nwafuReadFakeHelperCalls(t, logPath); len(calls) != 1 || calls[0].Fetch != 1 {
		t.Fatalf("helper calls = %+v, want exactly one fetch-1 call", calls)
	}
}

func TestNWAFULoginImageCaptchaRetryBudgetBounded(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "2")
	helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "wR0n,zZZZ,QQQQ")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaNeed = true
	})
	t.Setenv(nwafuCaptchaYoloCmdEnv, helper)
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded despite every image answer being wrong")
	}
	for _, want := range []string{"after 1 attempt(s)", "cas-password", "验证码"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if mock.passwordPosts != 2 || mock.imageCaptchaFetches != 2 || mock.captchaChecks != 2 {
		t.Fatalf("password=%d fetches=%d checks=%d, want 2/2/2", mock.passwordPosts, mock.imageCaptchaFetches, mock.captchaChecks)
	}
	if calls := nwafuReadFakeHelperCalls(t, logPath); len(calls) != 2 {
		t.Fatalf("helper invocations = %d, want 2 (bounded by NWAFU_CAPTCHA_MAX_ATTEMPTS=2)", len(calls))
	}
	if mock.totpSubmissions != 0 || mock.passportLogins != 0 || d.cookieHeader() != "" {
		t.Fatalf("totp=%d passport=%d cookie=%q; failed login must not publish state", mock.totpSubmissions, mock.passportLogins, d.cookieHeader())
	}
}

func TestNWAFULoginImageCaptchaDisabledFailsClearly(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	t.Setenv(nwafuCaptchaImageEnv, "off")
	helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "aB3x")
	t.Setenv(nwafuCaptchaYoloCmdEnv, helper)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaNeed = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded with image-captcha solving disabled")
	}
	for _, want := range []string{"after 1 attempt(s)", "cas-captcha", "automatic solving is disabled", "NWAFU_CAPTCHA_IMAGE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if mock.imageCaptchaFetches != 0 || mock.passwordPosts != 0 || mock.captchaChecks != 1 {
		t.Fatalf("fetches=%d password=%d checks=%d, want 0/0/1", mock.imageCaptchaFetches, mock.passwordPosts, mock.captchaChecks)
	}
	if calls := nwafuReadFakeHelperCalls(t, logPath); len(calls) != 0 {
		t.Fatalf("helper invocations = %d, want 0", len(calls))
	}
}

func TestNWAFULoginImageCaptchaProviderSelection(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "aB3x")
	t.Setenv(nwafuCaptchaYoloCmdEnv, helper)
	t.Setenv(nwafuCaptchaYoloProviderEnv, "cpu")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaNeed = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("nwafuLogin with NWAFU_CAPTCHA_YOLO_PROVIDER=cpu: %v", err)
	}
	if mock.imageCaptchaFetches != 1 {
		t.Fatalf("getCaptcha fetches=%d, want 1", mock.imageCaptchaFetches)
	}
	calls := nwafuReadFakeHelperCalls(t, logPath)
	if len(calls) != 1 || calls[0].Provider != "cpu" {
		t.Fatalf("helper calls = %+v, want one with --provider cpu", calls)
	}
}

func TestNWAFULoginImageCaptchaProviderInvalidFailsBeforeHelper(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "aB3x")
	t.Setenv(nwafuCaptchaYoloCmdEnv, helper)
	t.Setenv(nwafuCaptchaYoloProviderEnv, "rocm")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaNeed = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil || !strings.Contains(err.Error(), "invalid NWAFU_CAPTCHA_YOLO_PROVIDER") {
		t.Fatalf("invalid provider error = %v", err)
	}
	if mock.imageCaptchaFetches != 0 || mock.passwordPosts != 0 {
		t.Fatalf("fetches=%d password=%d, want 0/0", mock.imageCaptchaFetches, mock.passwordPosts)
	}
	if calls := nwafuReadFakeHelperCalls(t, logPath); len(calls) != 0 {
		t.Fatalf("helper invocations = %d, want 0", len(calls))
	}
}

func TestNWAFULoginImageCaptchaHelperFailuresAreClear(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		wantErrors []string
	}{
		{"strict provider failure", "exit3", []string{"cas-captcha", "exit status 3", "provider dml unavailable", "after 1 attempt(s)"}},
		{"non-JSON stdout", "badjson", []string{"cas-captcha", "decode NWAFU image-captcha helper JSON"}},
		{"invalid answer", "badanswer", []string{"cas-captcha", "invalid answer", "want 4 ASCII alphanumeric"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nwafuStubImageCaptchaEnv(t)
			stubNWAFUClock(t)
			stubNWAFUTestTimings(t)
			stubNoopWpsStorageSave(t)
			stubNWAFUCaptchaWait(t)
			helper, logPath := nwafuNewImageCaptchaFakeHelper(t, "aB3x")
			t.Setenv(nwafuCaptchaYoloCmdEnv, helper)
			t.Setenv("NWAFU_TEST_IMAGE_HELPER_MODE", tc.mode)
			mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
				m.imageCaptcha = true
				m.captchaNeed = true
			})
			d := &Wps{Addition: nwafuMockCreds()}
			_, err := d.nwafuLogin(context.Background())
			if err == nil {
				t.Fatal("nwafuLogin succeeded with a failing helper")
			}
			for _, want := range tc.wantErrors {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want substring %q", err, want)
				}
			}
			if mock.imageCaptchaFetches != 1 || mock.passwordPosts != 0 {
				t.Fatalf("fetches=%d password=%d, want 1/0", mock.imageCaptchaFetches, mock.passwordPosts)
			}
			calls := nwafuReadFakeHelperCalls(t, logPath)
			if len(calls) != 1 {
				t.Fatalf("helper invocations = %d, want 1", len(calls))
			}
			if _, statErr := os.Stat(calls[0].ImagePath); !os.IsNotExist(statErr) {
				t.Fatalf("captcha temp file %q was not removed after helper failure", calls[0].ImagePath)
			}
		})
	}
}

func TestNWAFULoginImageCaptchaMissingHelperFailsClearly(t *testing.T) {
	nwafuStubImageCaptchaEnv(t)
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	missing := filepath.Join(t.TempDir(), "no-such-yolo-helper.exe")
	t.Setenv(nwafuCaptchaYoloCmdEnv, missing)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.imageCaptcha = true
		m.captchaNeed = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded without an image-captcha helper")
	}
	for _, want := range []string{"cas-captcha", "helper", "not accessible", "after 1 attempt(s)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if mock.imageCaptchaFetches != 0 || mock.passwordPosts != 0 {
		t.Fatalf("fetches=%d password=%d, want 0/0", mock.imageCaptchaFetches, mock.passwordPosts)
	}
}

// TestNWAFUImageCaptchaNativeHelperOptIn runs the bundled native ONNX Runtime
// helper through the exact command/path/JSON contract used by the login flow.
// It is skipped in normal unit runs because it needs the distribution binaries
// and a real 80x30 captcha image. Example:
//
//	NWAFU_TEST_NATIVE_YOLO=1 NWAFU_TEST_NATIVE_YOLO_IMAGE=C:\...\captcha.jpg \
//	NWAFU_TEST_NATIVE_YOLO_HELPER=...\tools\captcha-yolo\bin\nwafu-captcha-yolo.cmd \
//	go test ./drivers/wps -run TestNWAFUImageCaptchaNativeHelperOptIn -v -count=1
func TestNWAFUImageCaptchaNativeHelperOptIn(t *testing.T) {
	if os.Getenv("NWAFU_TEST_NATIVE_YOLO") != "1" {
		t.Skip("set NWAFU_TEST_NATIVE_YOLO=1 and NWAFU_TEST_NATIVE_YOLO_IMAGE to run the native helper")
	}
	image, err := filepath.Abs(strings.TrimSpace(os.Getenv("NWAFU_TEST_NATIVE_YOLO_IMAGE")))
	if err != nil || strings.TrimSpace(os.Getenv("NWAFU_TEST_NATIVE_YOLO_IMAGE")) == "" {
		t.Fatal("NWAFU_TEST_NATIVE_YOLO_IMAGE must name a captcha image")
	}
	helper := strings.TrimSpace(os.Getenv("NWAFU_TEST_NATIVE_YOLO_HELPER"))
	if helper == "" {
		helper = filepath.Join("..", "..", filepath.FromSlash("tools/captcha-yolo/bin/nwafu-captcha-yolo.exe"))
	}
	helper, err = filepath.Abs(helper)
	if err != nil {
		t.Fatalf("resolve helper: %v", err)
	}
	if _, err := os.Stat(helper); err != nil {
		t.Fatalf("native helper %q: %v", helper, err)
	}
	start := time.Now()
	result, err := nwafuRunImageCaptchaHelper(context.Background(), helper, image, "auto")
	if err != nil {
		t.Fatalf("native helper failed: %v", err)
	}
	answer, ok := nwafuImageCaptchaAnswer(result.Text)
	if !ok {
		t.Fatalf("native helper returned invalid text %q", result.Text)
	}
	t.Logf("native helper: text=%s confidence=%.3f provider_requested=%s provider_used=%s fallback_reason=%q elapsed=%s",
		answer, result.Confidence, result.ProviderRequested, result.ProviderUsed, result.FallbackReason, time.Since(start).Round(time.Millisecond))
	if result.ProviderUsed == "" {
		t.Error("native helper did not report provider_used")
	}
	if !strings.HasPrefix(result.ProviderUsed, "cpu") && !strings.Contains(result.ProviderUsed, "CPUExecutionProvider") {
		t.Logf("native helper used accelerator provider %q on this host", result.ProviderUsed)
	}
}
