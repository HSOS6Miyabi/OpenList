package wps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain doubles as the fake WPS email login helper process: helper tests
// point the driver at this test binary (or at WPS_NODE=this binary for the
// .mjs path) and the child branch below speaks the helper's documented
// contract (WPS_EMAIL/WPS_PASSWORD env, --cookie-out, JSON stdout, stderr
// diagnostics, non-zero exit on failure). No Node.js or browser is needed for
// the deterministic tests.
func TestMain(m *testing.M) {
	if os.Getenv("OPENLIST_TEST_WPS_EMAIL_TREE_CHILD") == "1" {
		os.Exit(runFakeWPSEmailTreeChild())
	}
	if os.Getenv("OPENLIST_TEST_WPS_EMAIL_HELPER") == "1" || os.Getenv("OPENLIST_TEST_WPS_EMAIL_NODE") == "1" {
		os.Exit(runFakeWPSEmailHelperProcess())
	}
	os.Exit(m.Run())
}

// runFakeWPSEmailTreeChild is a grandchild process that keeps appending to a
// heartbeat file. A helper timeout test uses it to prove that not only the
// direct helper (or cmd.exe wrapper) was killed but the whole process tree.
func runFakeWPSEmailTreeChild() int {
	heartbeat := os.Getenv("OPENLIST_TEST_WPS_EMAIL_HEARTBEAT")
	if heartbeat == "" {
		return 2
	}
	for i := 0; i < 400; i++ {
		if f, err := os.OpenFile(heartbeat, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString("tick\n")
			_ = f.Close()
		}
		time.Sleep(25 * time.Millisecond)
	}
	return 0
}

const (
	wpsEmailMockAddress   = "mock@example.com"
	wpsEmailMockPassword  = "mock-password-123"
	wpsEmailMockCookie    = "wps_sid=" + nwafuMockWPSID + "; kso_sid=" + nwafuMockKSOSID + "; exp=259200; nexp=129600"
	wpsEmailMockLoginMode = "email:m***k@example.com"
)

func runFakeWPSEmailHelperProcess() int {
	args := os.Args[1:]
	cookieOut := ""
	headed := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--cookie-out":
			if i+1 < len(args) {
				cookieOut = args[i+1]
				i++
			}
		case "--headed":
			headed = true
		}
	}
	mode := "direct"
	if os.Getenv("OPENLIST_TEST_WPS_EMAIL_NODE") == "1" {
		mode = "node"
	}
	email, password := os.Getenv("WPS_EMAIL"), os.Getenv("WPS_PASSWORD")
	if logPath := os.Getenv("OPENLIST_TEST_WPS_EMAIL_LOG"); logPath != "" {
		record, _ := json.Marshal(map[string]interface{}{
			"mode":        mode,
			"args":        args,
			"headed":      headed,
			"cookie_out":  cookieOut,
			"email":       email,
			"email_ok":    email == wpsEmailMockAddress,
			"password_ok": password == wpsEmailMockPassword,
		})
		if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(record, '\n'))
			_ = f.Close()
		}
	}
	okLine := func(cookieBytes int) {
		payload, _ := json.Marshal(map[string]interface{}{
			"result":       "ok",
			"email":        email,
			"userid":       1662033382,
			"loginmode":    wpsEmailMockLoginMode,
			"cookie_bytes": cookieBytes,
		})
		fmt.Fprintln(os.Stdout, string(payload))
	}
	switch os.Getenv("OPENLIST_TEST_WPS_EMAIL_MODE") {
	case "fail":
		fmt.Fprintf(os.Stderr, "simulated helper failure email=%s password=%s wps_sid=leaked-cookie-token\n", email, password)
		return 1
	case "sleep":
		time.Sleep(2 * time.Second)
		return 1
	case "garbage":
		fmt.Fprintln(os.Stdout, "this is not a json object")
		return 0
	case "empty-cookie":
		if cookieOut != "" {
			_ = os.WriteFile(cookieOut, []byte(""), 0o600)
		}
		okLine(0)
		return 0
	case "no-cookie-file":
		okLine(10)
		return 0
	case "bad-cookie":
		if cookieOut != "" {
			_ = os.WriteFile(cookieOut, []byte("kso_sid=no-wps-sid; exp=1"), 0o600)
		}
		okLine(25)
		return 0
	case "newline-cookie":
		if cookieOut != "" {
			_ = os.WriteFile(cookieOut, []byte(wpsEmailMockCookie+"\nX-Injected: 1"), 0o600)
		}
		okLine(len(wpsEmailMockCookie) + 13)
		return 0
	case "result-not-ok":
		fmt.Fprintln(os.Stdout, `{"result":"failed","msg":"bad credentials"}`)
		return 0
	case "tree":
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, "tree helper executable:", err)
			return 1
		}
		heartbeat := os.Getenv("OPENLIST_TEST_WPS_EMAIL_HEARTBEAT")
		if heartbeat == "" {
			fmt.Fprintln(os.Stderr, "tree helper heartbeat path missing")
			return 2
		}
		child := exec.Command(exe)
		child.Env = append(os.Environ(), "OPENLIST_TEST_WPS_EMAIL_TREE_CHILD=1", "OPENLIST_TEST_WPS_EMAIL_HEARTBEAT="+heartbeat)
		// Inherit stdout/stderr so the grandchild holds the helper's pipes:
		// WaitDelay bounds Wait even if the child survives a direct kill.
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "start tree child:", err)
			return 1
		}
		time.Sleep(60 * time.Second)
		return 1
	}
	if cookieOut == "" {
		fmt.Fprintln(os.Stderr, "missing --cookie-out")
		return 2
	}
	cookie := os.Getenv("OPENLIST_TEST_WPS_EMAIL_COOKIE")
	if cookie == "" {
		cookie = wpsEmailMockCookie
	}
	if err := os.WriteFile(cookieOut, []byte(cookie), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "write cookie:", err)
		return 1
	}
	okLine(len(cookie))
	return 0
}

type wpsEmailFakeInvocation struct {
	Mode       string   `json:"mode"`
	Args       []string `json:"args"`
	Headed     bool     `json:"headed"`
	CookieOut  string   `json:"cookie_out"`
	Email      string   `json:"email"`
	EmailOK    bool     `json:"email_ok"`
	PasswordOK bool     `json:"password_ok"`
}

func readWPSFakeEmailInvocations(t *testing.T, path string) []wpsEmailFakeInvocation {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("read fake helper log: %v", err)
	}
	var out []wpsEmailFakeInvocation
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var inv wpsEmailFakeInvocation
		if err := json.Unmarshal([]byte(line), &inv); err != nil {
			t.Fatalf("decode fake helper log line %q: %v", line, err)
		}
		out = append(out, inv)
	}
	return out
}

func testExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

// stubWPSFakeEmailHelperEnv makes this test binary act as the helper
// subprocess and clears every helper/credential environment input so tests do
// not depend on the developer shell.
func stubWPSFakeEmailHelperEnv(t *testing.T) (exe, logPath string) {
	t.Helper()
	exe = testExecutable(t)
	logPath = filepath.Join(t.TempDir(), "helper-invocations.jsonl")
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_HELPER", "1")
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_LOG", logPath)
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_MODE", "")
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_COOKIE", "")
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_NODE", "")
	t.Setenv("WPS_NODE", "")
	t.Setenv("WPS_EMAIL", "")
	t.Setenv("WPS_PASSWORD", "")
	t.Setenv("WPS_EMAIL_HELPER", "")
	t.Setenv("OPENLIST_WPS_EMAIL_HELPER", "")
	t.Setenv("WPS_EMAIL_HELPER_DIR", "")
	return exe, logPath
}

func clearWPSNativeCredentialEnv(t *testing.T) {
	t.Helper()
	t.Setenv("WPS_EMAIL", "")
	t.Setenv("WPS_PASSWORD", "")
	t.Setenv("WPS_EMAIL_HELPER", "")
	t.Setenv("OPENLIST_WPS_EMAIL_HELPER", "")
	t.Setenv("WPS_EMAIL_HELPER_DIR", "")
	t.Setenv("WPS_NODE", "")
}

func stubWPSEmailTestTimings(t *testing.T) {
	t.Helper()
	prevAttempts, prevDelay, prevMax := wpsEmailLoginMaxAttempts, wpsEmailLoginRetryDelay, wpsEmailLoginMaxRetry
	prevRetryWait, prevRetryCount := nwafuWPSAuthRetryWaitTime, nwafuWPSAuthRetryCount
	wpsEmailLoginRetryDelay = time.Millisecond
	wpsEmailLoginMaxRetry = 2 * time.Millisecond
	nwafuWPSAuthRetryWaitTime = time.Millisecond
	nwafuWPSAuthRetryCount = 1
	t.Cleanup(func() {
		wpsEmailLoginMaxAttempts, wpsEmailLoginRetryDelay, wpsEmailLoginMaxRetry = prevAttempts, prevDelay, prevMax
		nwafuWPSAuthRetryWaitTime, nwafuWPSAuthRetryCount = prevRetryWait, prevRetryCount
	})
}

func stubWPSNativeLoginAttempt(t *testing.T, fn func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error)) *atomic.Int32 {
	t.Helper()
	previous := wpsEmailLoginAttemptFunc
	var calls atomic.Int32
	wpsEmailLoginAttemptFunc = func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		calls.Add(1)
		return fn(ctx, email, password, helper, headed)
	}
	t.Cleanup(func() { wpsEmailLoginAttemptFunc = previous })
	return &calls
}

func wpsEmailSuccessResult() *wpsEmailLoginResult {
	return &wpsEmailLoginResult{Cookie: wpsEmailMockCookie, Email: wpsEmailMockAddress, UserID: 1662033382, LoginMode: wpsEmailMockLoginMode}
}

// ---- Helper subprocess tests ------------------------------------------------

func TestWPSEmailHelperSubprocessContract(t *testing.T) {
	exe, logPath := stubWPSFakeEmailHelperEnv(t)
	res, err := wpsEmailLoginViaHelper(context.Background(), wpsEmailMockAddress, wpsEmailMockPassword, exe, false)
	if err != nil {
		t.Fatalf("wpsEmailLoginViaHelper: %v", err)
	}
	if res.Cookie != wpsEmailMockCookie {
		t.Fatalf("cookie = %q, want %q", res.Cookie, wpsEmailMockCookie)
	}
	if res.UserID != 1662033382 || res.LoginMode != wpsEmailMockLoginMode {
		t.Fatalf("helper metadata = %+v", res)
	}
	invocations := readWPSFakeEmailInvocations(t, logPath)
	if len(invocations) != 1 {
		t.Fatalf("helper invocations = %d, want 1", len(invocations))
	}
	inv := invocations[0]
	if inv.Mode != "direct" || inv.Headed {
		t.Fatalf("invocation mode/headed = %q/%v, want direct/false", inv.Mode, inv.Headed)
	}
	if !inv.EmailOK || !inv.PasswordOK || inv.Email != wpsEmailMockAddress {
		t.Fatalf("helper credentials env not passed correctly: %+v", inv)
	}
	if inv.CookieOut == "" || strings.Contains(inv.CookieOut, "wps-email") == false {
		t.Fatalf("--cookie-out not passed: %+v", inv)
	}
	if _, err := os.Stat(inv.CookieOut); !os.IsNotExist(err) {
		t.Fatalf("cookie temp file was not cleaned up: %v", err)
	}
}

func TestWPSEmailHelperNodeScriptAndHeaded(t *testing.T) {
	exe, logPath := stubWPSFakeEmailHelperEnv(t)
	t.Setenv("WPS_NODE", exe)
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_NODE", "1")
	// Keep the direct-helper marker off so the child runs the "node" branch.
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_HELPER", "")
	dir := t.TempDir()
	script := filepath.Join(dir, "wps-email-login.mjs")
	if err := os.WriteFile(script, []byte("// fake node helper\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := wpsEmailLoginViaHelper(context.Background(), wpsEmailMockAddress, wpsEmailMockPassword, dir, true)
	if err != nil {
		t.Fatalf("wpsEmailLoginViaHelper with .mjs helper: %v", err)
	}
	if res.Cookie != wpsEmailMockCookie {
		t.Fatalf("cookie = %q", res.Cookie)
	}
	invocations := readWPSFakeEmailInvocations(t, logPath)
	if len(invocations) != 1 {
		t.Fatalf("helper invocations = %d, want 1", len(invocations))
	}
	inv := invocations[0]
	if inv.Mode != "node" || !inv.Headed {
		t.Fatalf("invocation mode/headed = %q/%v, want node/true", inv.Mode, inv.Headed)
	}
	if len(inv.Args) == 0 || !strings.HasSuffix(inv.Args[0], "wps-email-login.mjs") {
		t.Fatalf("node helper args = %v, want script first", inv.Args)
	}
	if !inv.EmailOK || !inv.PasswordOK {
		t.Fatalf("helper credentials env not passed correctly: %+v", inv)
	}
}

func TestWPSEmailHelperCommandErrors(t *testing.T) {
	exe, logPath := stubWPSFakeEmailHelperEnv(t)
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_HELPER", "1")
	exeDir := filepath.Dir(exe)

	t.Run("missing helper path", func(t *testing.T) {
		_, err := wpsEmailLoginViaHelper(context.Background(), wpsEmailMockAddress, wpsEmailMockPassword, filepath.Join(exeDir, "does-not-exist-helper.exe"), false)
		if err == nil || !strings.Contains(err.Error(), "helper not found at") {
			t.Fatalf("error = %v, want helper not found", err)
		}
	})
	t.Run("helper failure redacts credentials and cookies", func(t *testing.T) {
		t.Setenv("OPENLIST_TEST_WPS_EMAIL_MODE", "fail")
		_, err := wpsEmailLoginViaHelper(context.Background(), wpsEmailMockAddress, wpsEmailMockPassword, exe, false)
		if err == nil {
			t.Fatal("expected helper failure")
		}
		msg := err.Error()
		if !strings.Contains(msg, "simulated helper failure") {
			t.Fatalf("error %q lost helper diagnostic", msg)
		}
		if strings.Contains(msg, wpsEmailMockPassword) || strings.Contains(msg, wpsEmailMockAddress) || strings.Contains(msg, "leaked-cookie-token") {
			t.Fatalf("helper diagnostic leaked a secret: %q", msg)
		}
		if !strings.Contains(msg, "password=***") || !strings.Contains(msg, "wps_sid=***") {
			t.Fatalf("helper diagnostic was not redacted: %q", msg)
		}
	})
	t.Run("helper timeout", func(t *testing.T) {
		t.Setenv("OPENLIST_TEST_WPS_EMAIL_MODE", "sleep")
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		_, err := wpsEmailLoginViaHelper(ctx, wpsEmailMockAddress, wpsEmailMockPassword, exe, false)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("error = %v, want helper timeout", err)
		}
	})
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"garbage", "stdout is not the expected JSON object"},
		{"empty-cookie", "empty cookie header"},
		{"no-cookie-file", "--cookie-out"},
		{"bad-cookie", "missing wps_sid"},
		{"newline-cookie", "control character"},
		{"result-not-ok", `result "failed"`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("OPENLIST_TEST_WPS_EMAIL_MODE", tc.mode)
			_, err := wpsEmailLoginViaHelper(context.Background(), wpsEmailMockAddress, wpsEmailMockPassword, exe, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
	invocations := readWPSFakeEmailInvocations(t, logPath)
	if len(invocations) == 0 {
		t.Fatal("fake helper did not record any invocation")
	}
}

func TestWPSEmailHelperCommandTimeoutWiring(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	helper := filepath.Join(t.TempDir(), "wps-email-login.mjs")
	if err := os.WriteFile(helper, []byte("// fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WPS_NODE", "node")
	cmd, err := wpsEmailHelperCommand(context.Background(), helper, false, "cookie.txt")
	if err != nil {
		t.Fatalf("wpsEmailHelperCommand: %v", err)
	}
	if cmd.WaitDelay != wpsEmailHelperWaitDelay || cmd.WaitDelay <= 0 {
		t.Fatalf("WaitDelay = %s, want %s", cmd.WaitDelay, wpsEmailHelperWaitDelay)
	}
	if cmd.Cancel == nil {
		t.Fatal("Cancel hook is nil; timeout would not terminate the helper process tree")
	}
	if got := wpsEmailHelperTimeoutBudget() + wpsEmailProcessKillTimeout + wpsEmailHelperWaitDelay; got != wpsEmailLoginAttemptTimeout {
		t.Fatalf("helper budget + cleanup grace = %s, want overall %s", got, wpsEmailLoginAttemptTimeout)
	}
}

func assertWPSFakeTreeStops(t *testing.T, heartbeat string, elapsed, maxElapsed time.Duration) {
	t.Helper()
	if elapsed > maxElapsed {
		t.Fatalf("helper timeout took %s, want < %s", elapsed, maxElapsed)
	}
	deadline := time.Now().Add(1500 * time.Millisecond)
	var sizeAfter int64
	for {
		if info, err := os.Stat(heartbeat); err == nil && info.Size() > 0 {
			sizeAfter = info.Size()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild never wrote a heartbeat (helper timeout elapsed %s)", elapsed)
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(350 * time.Millisecond)
	info, err := os.Stat(heartbeat)
	if err != nil {
		t.Fatalf("stat heartbeat: %v", err)
	}
	if info.Size() != sizeAfter {
		t.Fatalf("grandchild kept writing after helper timeout (%d -> %d bytes): process tree was not killed", sizeAfter, info.Size())
	}
}

func TestWPSEmailHelperTimeoutKillsProcessTree(t *testing.T) {
	exe, _ := stubWPSFakeEmailHelperEnv(t)
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_MODE", "tree")
	heartbeat := filepath.Join(t.TempDir(), "heartbeat.txt")
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_HEARTBEAT", heartbeat)
	previousWait := wpsEmailHelperWaitDelay
	wpsEmailHelperWaitDelay = 2 * time.Second
	t.Cleanup(func() { wpsEmailHelperWaitDelay = previousWait })

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := wpsEmailLoginViaHelper(ctx, wpsEmailMockAddress, wpsEmailMockPassword, exe, false)
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v, want helper timeout", err)
	}
	assertWPSFakeTreeStops(t, heartbeat, elapsed, 4*time.Second)
}

func TestWPSEmailHelperCmdTimeoutKillsProcessTree(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("cmd.exe helper wrapper is Windows-only")
	}
	exe, _ := stubWPSFakeEmailHelperEnv(t)
	dir := filepath.Join(t.TempDir(), "helper dir with spaces")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmdPath := filepath.Join(dir, "wps-email-login.cmd")
	script := "@echo off\r\n\"" + exe + "\" %*\r\n"
	if err := os.WriteFile(cmdPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_MODE", "tree")
	heartbeat := filepath.Join(t.TempDir(), "heartbeat.txt")
	t.Setenv("OPENLIST_TEST_WPS_EMAIL_HEARTBEAT", heartbeat)
	previousWait := wpsEmailHelperWaitDelay
	wpsEmailHelperWaitDelay = 2 * time.Second
	t.Cleanup(func() { wpsEmailHelperWaitDelay = previousWait })

	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := wpsEmailLoginViaHelper(ctx, wpsEmailMockAddress, wpsEmailMockPassword, cmdPath, false)
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v, want helper timeout for .cmd wrapper", err)
	}
	assertWPSFakeTreeStops(t, heartbeat, elapsed, 5*time.Second)
}

func TestResolveWPSEmailHelper(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	t.Run("explicit missing path", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-helper.exe")
		if _, err := resolveWPSEmailHelper(missing); err == nil || !strings.Contains(err.Error(), "helper not found at") {
			t.Fatalf("error = %v, want not found at", err)
		}
	})
	t.Run("explicit directory prefers executable", func(t *testing.T) {
		dir := t.TempDir()
		mjs := filepath.Join(dir, "wps-email-login.mjs")
		exePath := filepath.Join(dir, "wps-email-login-helper.exe")
		if err := os.WriteFile(mjs, []byte("js"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exePath, []byte("exe"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := resolveWPSEmailHelper(dir)
		if err != nil {
			t.Fatalf("resolve helper dir: %v", err)
		}
		if got != exePath && got != mustAbs(t, exePath) {
			t.Fatalf("resolved = %q, want exe %q", got, exePath)
		}
	})
	t.Run("env path", func(t *testing.T) {
		helper := filepath.Join(t.TempDir(), "custom-helper.exe")
		if err := os.WriteFile(helper, []byte("exe"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WPS_EMAIL_HELPER", helper)
		got, err := resolveWPSEmailHelper("")
		if err != nil {
			t.Fatalf("resolve from env: %v", err)
		}
		if got != helper && got != mustAbs(t, helper) {
			t.Fatalf("resolved = %q, want %q", got, helper)
		}
	})
	t.Run("auto discovery from working directory", func(t *testing.T) {
		tmp := t.TempDir()
		helperDir := filepath.Join(tmp, "tools", "wps-email-login")
		if err := os.MkdirAll(helperDir, 0o755); err != nil {
			t.Fatal(err)
		}
		helper := filepath.Join(helperDir, "wps-email-login.mjs")
		if err := os.WriteFile(helper, []byte("js"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(tmp)
		got, err := resolveWPSEmailHelper("")
		if err != nil {
			t.Fatalf("resolve auto: %v", err)
		}
		if got != mustAbs(t, helper) {
			t.Fatalf("resolved = %q, want %q", got, mustAbs(t, helper))
		}
	})
	t.Run("parent directory is not searched", func(t *testing.T) {
		tmp := t.TempDir()
		helperDir := filepath.Join(tmp, "tools", "wps-email-login")
		if err := os.MkdirAll(helperDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(helperDir, "wps-email-login.mjs"), []byte("js"), 0o600); err != nil {
			t.Fatal(err)
		}
		work := filepath.Join(tmp, "nested", "pkg")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(work)
		got, err := resolveWPSEmailHelper("")
		if err == nil {
			t.Fatalf("resolved helper %q from a parent directory, want not found", got)
		}
		if !strings.Contains(err.Error(), "helper not found") {
			t.Fatalf("error = %v, want helper not found", err)
		}
	})
	t.Run("stale explicit path never falls back", func(t *testing.T) {
		valid := filepath.Join(t.TempDir(), "wps-email-login.mjs")
		if err := os.WriteFile(valid, []byte("js"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WPS_EMAIL_HELPER", valid)
		stale := filepath.Join(t.TempDir(), "removed-helper", "wps-email-login.mjs")
		_, err := resolveWPSEmailHelper(stale)
		if err == nil || !strings.Contains(err.Error(), "helper not found at") || !strings.Contains(err.Error(), "never falls back") {
			t.Fatalf("error = %v, want stale explicit-path error without fallback", err)
		}
	})
	t.Run("node script requires node", func(t *testing.T) {
		dir := t.TempDir()
		script := filepath.Join(dir, "wps-email-login.mjs")
		if err := os.WriteFile(script, []byte("js"), 0o600); err != nil {
			t.Fatal(err)
		}
		previous := wpsEmailLookPath
		wpsEmailLookPath = func(string) (string, error) { return "", errors.New("not found") }
		t.Cleanup(func() { wpsEmailLookPath = previous })
		t.Setenv("WPS_NODE", "")
		cmd, err := wpsEmailHelperCommand(context.Background(), script, false, "cookie.txt")
		if err == nil || !strings.Contains(err.Error(), "Node.js") {
			t.Fatalf("error = %v, want Node.js hint", err)
		}
		if cmd != nil {
			t.Fatalf("cmd = %v, want nil", cmd)
		}
	})
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("abs(%q): %v", path, err)
	}
	return abs
}

func TestParseWPSEmailHelperOutput(t *testing.T) {
	if _, err := parseWPSEmailHelperOutput(nil); err == nil {
		t.Fatal("empty stdout accepted")
	}
	if _, err := parseWPSEmailHelperOutput([]byte("noise\n{\"result\":\"failed\"}\n")); err == nil || !strings.Contains(err.Error(), `result "failed"`) {
		t.Fatalf("unexpected error: %v", err)
	}
	res, err := parseWPSEmailHelperOutput([]byte("a warning\n{\"result\":\"ok\",\"email\":\"x\",\"userid\":7,\"loginmode\":\"email:x\",\"cookie_bytes\":3}\n"))
	if err != nil {
		t.Fatalf("parse output with leading noise: %v", err)
	}
	if res.Result != "ok" || res.UserID != 7 || res.CookieBytes != 3 {
		t.Fatalf("parsed = %+v", res)
	}
}

func TestNormalizeWPSEmailCookie(t *testing.T) {
	if _, err := normalizeWPSEmailCookie("  "); err == nil {
		t.Fatal("empty cookie accepted")
	}
	if _, err := normalizeWPSEmailCookie("kso_sid=x; exp=1"); err == nil || !strings.Contains(err.Error(), "missing wps_sid") {
		t.Fatalf("missing wps_sid error = %v", err)
	}
	if _, err := normalizeWPSEmailCookie("wps_sid=x\r\nX-Evil: 1"); err == nil || !strings.Contains(err.Error(), "control character") {
		t.Fatalf("control char error = %v", err)
	}
	if _, err := normalizeWPSEmailCookie("wps_sid=x; " + strings.Repeat("a", wpsEmailCookieMaxBytes)); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized cookie error = %v", err)
	}
	got, err := normalizeWPSEmailCookie("Cookie: wps_sid=x; kso_sid=y; exp=259200")
	if err != nil {
		t.Fatalf("normalize valid cookie: %v", err)
	}
	if got != "wps_sid=x; kso_sid=y; exp=259200" {
		t.Fatalf("normalized cookie = %q", got)
	}
}

func TestRedactWPSEmailDiagnostics(t *testing.T) {
	in := "email=mock@example.com password=mock-password-123 wps_sid=secret-value; rtk=another; exp=64800"
	got := redactWPSEmailDiagnostics(in, wpsEmailMockAddress, wpsEmailMockPassword)
	for _, secret := range []string{wpsEmailMockAddress, wpsEmailMockPassword, "secret-value", "another"} {
		if strings.Contains(got, secret) {
			t.Fatalf("redacted diagnostics still contain %q: %q", secret, got)
		}
	}
	if !strings.Contains(got, "exp=64800") {
		t.Fatalf("non-secret TTL was redacted unnecessarily: %q", got)
	}
	if got := tailRunes("abcdef", 3); got != "def" {
		t.Fatalf("tailRunes = %q", got)
	}
	if got := tailRunes("abc", 3); got != "abc" {
		t.Fatalf("tailRunes short = %q", got)
	}
}
