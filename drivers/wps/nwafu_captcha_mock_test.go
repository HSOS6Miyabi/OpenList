package wps

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"
)

// stubNWAFUCaptchaWait records every drag-duration wait and returns
// immediately so mock flow tests do not spend sum(tracks[].c) per challenge.
// It also verifies the wait happens before the verify POST via the mock call
// order.
func stubNWAFUCaptchaWait(t *testing.T) *[]time.Duration {
	t.Helper()
	previous := nwafuCaptchaSleep
	waits := make([]time.Duration, 0, 4)
	nwafuCaptchaSleep = func(ctx context.Context, delay time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		waits = append(waits, delay)
		return nil
	}
	t.Cleanup(func() { nwafuCaptchaSleep = previous })
	return &waits
}

func nwafuMockCallIndex(m *nwafuMock, needle string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, call := range m.sequence {
		if strings.Contains(call, needle) {
			return i
		}
	}
	return -1
}

func nwafuMockSliderWaitSum(t *testing.T, payloadJSON string) time.Duration {
	t.Helper()
	var payload struct {
		Tracks []struct {
			C int64 `json:"c"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatalf("decode slider payload: %v", err)
	}
	var total int64
	for _, track := range payload.Tracks {
		total += track.C
	}
	return time.Duration(total) * time.Millisecond
}

func nwafuMockSliderMoveLength(t *testing.T, payloadJSON string) float64 {
	t.Helper()
	var payload struct {
		MoveLength float64 `json:"moveLength"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatalf("decode slider payload: %v", err)
	}
	return payload.MoveLength
}

func TestNWAFULoginAutoSolvesRequiredSliderCaptcha(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	waits := stubNWAFUCaptchaWait(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaNeed = true
		m.captchaPasswordRequired = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	delay, err := d.nwafuLogin(context.Background())
	if err != nil {
		t.Fatalf("nwafuLogin with captcha: %v", err)
	}
	if delay != 36*time.Hour {
		t.Fatalf("renewal delay = %s, want 36h", delay)
	}
	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("captcha login did not publish the WPS session: %q", d.cookieHeader())
	}
	if mock.passwordPosts != 1 || mock.totpSubmissions != 1 || mock.passportLogins != 1 {
		t.Fatalf("password=%d totp=%d passport=%d, want 1/1/1", mock.passwordPosts, mock.totpSubmissions, mock.passportLogins)
	}
	if mock.captchaChecks != 1 || mock.captchaToSliderCalls != 1 || mock.captchaChallenges != 1 || mock.captchaVerifies != 1 {
		t.Fatalf("captcha calls check=%d toSlider=%d open=%d verify=%d, want 1/1/1/1",
			mock.captchaChecks, mock.captchaToSliderCalls, mock.captchaChallenges, mock.captchaVerifies)
	}
	if mock.captchaAcceptedExecution != "e1s1" || mock.captchaAcceptedSalt != nwafuMockSalt {
		t.Fatalf("accepted password tokens = (%q,%q), want initial (e1s1,%s)", mock.captchaAcceptedExecution, mock.captchaAcceptedSalt, nwafuMockSalt)
	}
	// Solver verified the slider in the same session before the password POST.
	verifyIdx := nwafuMockCallIndex(mock, "/common/verifySliderCaptcha.htl")
	passwordIdx := nwafuMockCallIndex(mock, "POST authserver.nwafu.edu.cn /authserver/login")
	if verifyIdx < 0 || passwordIdx < 0 || verifyIdx >= passwordIdx {
		t.Fatalf("verifySliderCaptcha index=%d, password POST index=%d; want verify first", verifyIdx, passwordIdx)
	}
	if len(*waits) != 1 {
		t.Fatalf("captcha waits = %v, want exactly one sum(tracks[].c) wait", *waits)
	}
	if len(mock.captchaPayloads) != 1 || mock.captchaPayloadCases[0] != "case1" {
		t.Fatalf("verified payloads = %d cases=%v, want one case1 payload", len(mock.captchaPayloads), mock.captchaPayloadCases)
	}
	payload := mock.captchaLastPayload
	if got, want := nwafuMockSliderMoveLength(t, payload), 234.0*280.0/590.0; got != want {
		t.Fatalf("solved moveLength = %.15f, want %.15f", got, want)
	}
	if got, want := (*waits)[0], nwafuMockSliderWaitSum(t, payload); got != want {
		t.Fatalf("captcha wait = %s, want sum(c) = %s", got, want)
	}
	if got, want := mock.captchaLastCase, "case1"; got != want {
		t.Fatalf("challenge case = %q, want %q", got, want)
	}
	// Re-decrypt the sign as the server did, with the key derived from the
	// fixture's smallImage tail, and check the exact payload JSON.
	small := nwafuCaptchaFixture(t, "case1", "smallImage.png")
	key, err := nwafuSliderSafeSecureKey(small)
	if err != nil {
		t.Fatalf("safeSecure key: %v", err)
	}
	if string(key) != "ORsqNMxap38NF8Xc" {
		t.Fatalf("case1 key = %q", key)
	}
	if !strings.HasPrefix(payload, `{"canvasLength":280,"moveLength":`) {
		t.Fatalf("verified payload JSON = %s", payload)
	}
}

func TestNWAFULoginRetriesCaptchaOnRefreshedForm(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	waits := stubNWAFUCaptchaWait(t)
	// The first password POST (with correct credentials) is rejected with a
	// captcha error and a refreshed form whose execution/salt have rotated.
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) { m.captchaAfterFailure = true })
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("nwafuLogin should recover on the refreshed form: %v", err)
	}
	if mock.captchaChecks != 2 || mock.passwordPosts != 2 {
		t.Fatalf("checkNeedCaptcha calls=%d password posts=%d, want 2/2", mock.captchaChecks, mock.passwordPosts)
	}
	if mock.captchaToSliderCalls != 1 || mock.captchaChallenges != 1 || mock.captchaVerifies != 1 {
		t.Fatalf("captcha calls toSlider=%d open=%d verify=%d, want 1/1/1", mock.captchaToSliderCalls, mock.captchaChallenges, mock.captchaVerifies)
	}
	if len(mock.captchaPasswordTokens) != 2 || mock.captchaPasswordTokens[0] != "e1s1" || mock.captchaPasswordTokens[1] != "e2s2" {
		t.Fatalf("password POST executions = %v, want [e1s1 e2s2]", mock.captchaPasswordTokens)
	}
	if mock.captchaAcceptedExecution != "e2s2" || mock.captchaAcceptedSalt != "salt000000000001" {
		t.Fatalf("accepted refreshed tokens = (%q,%q), want (e2s2,salt000000000001)", mock.captchaAcceptedExecution, mock.captchaAcceptedSalt)
	}
	if mock.totpSubmissions != 1 || mock.passportLogins != 1 {
		t.Fatalf("totp=%d passport=%d, want 1/1", mock.totpSubmissions, mock.passportLogins)
	}
	if len(*waits) != 1 {
		t.Fatalf("captcha waits = %v, want one", *waits)
	}
}

func TestNWAFULoginForceCaptchaWhenPrecheckSaysNo(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	waits := stubNWAFUCaptchaWait(t)
	t.Setenv(nwafuCaptchaForceEnv, "1")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) { m.captchaPasswordRequired = true })
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("forced-captcha login: %v", err)
	}
	if mock.captchaChecks != 1 || mock.captchaChallenges != 1 || mock.captchaVerifies != 1 {
		t.Fatalf("captcha calls check=%d open=%d verify=%d, want 1/1/1", mock.captchaChecks, mock.captchaChallenges, mock.captchaVerifies)
	}
	if mock.passwordPosts != 1 || mock.captchaAcceptedExecution != "e1s1" {
		t.Fatalf("password posts=%d accepted exec=%q, want 1/e1s1", mock.passwordPosts, mock.captchaAcceptedExecution)
	}
	if len(*waits) != 1 {
		t.Fatalf("captcha waits = %v, want one", *waits)
	}
}

func TestNWAFULoginPrecheckFailureDefersAndSolvesAfterGenericReject(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	waits := stubNWAFUCaptchaWait(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaCheckFailStatus = http.StatusServiceUnavailable
		m.captchaPasswordRequired = true
		m.captchaFailMessage = "登录失败，请稍后再试"
	})
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("nwafuLogin should defer the failed precheck and recover: %v", err)
	}
	if mock.captchaChecks != 2 || mock.passwordPosts != 2 {
		t.Fatalf("checkNeedCaptcha calls=%d password posts=%d, want 2/2", mock.captchaChecks, mock.passwordPosts)
	}
	if mock.captchaChallenges != 1 || mock.captchaVerifies != 1 {
		t.Fatalf("captcha challenges=%d verifies=%d, want 1/1", mock.captchaChallenges, mock.captchaVerifies)
	}
	if len(mock.captchaPasswordTokens) != 2 || mock.captchaPasswordTokens[0] != "e1s1" || mock.captchaPasswordTokens[1] != "e2s2" {
		t.Fatalf("password POST executions = %v, want [e1s1 e2s2]", mock.captchaPasswordTokens)
	}
	if mock.captchaAcceptedExecution != "e2s2" || mock.captchaAcceptedSalt != "salt000000000001" {
		t.Fatalf("accepted refreshed tokens = (%q,%q)", mock.captchaAcceptedExecution, mock.captchaAcceptedSalt)
	}
	if mock.totpSubmissions != 1 || len(*waits) != 1 {
		t.Fatalf("totp=%d waits=%v, want 1 and one wait", mock.totpSubmissions, *waits)
	}
}

func TestNWAFULoginPrecheckFailureDoesNotRetryWrongPasswordWithForm(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaCheckFailStatus = http.StatusServiceUnavailable
		m.passwordReject = true
		m.passwordRejectWithForm = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded with wrong credentials")
	}
	for _, want := range []string{"after 1 attempt(s)", "cas-password", "用户名或密码错误"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if mock.passwordPosts != 1 || mock.captchaChallenges != 0 || mock.captchaToSliderCalls != 0 {
		t.Fatalf("password posts=%d open=%d toSlider=%d, want 1/0/0 (wrong credentials must not burn a captcha retry)",
			mock.passwordPosts, mock.captchaChallenges, mock.captchaToSliderCalls)
	}
	if mock.totpSubmissions != 0 {
		t.Fatalf("TOTP submissions = %d, want 0", mock.totpSubmissions)
	}
}

func TestNWAFUCaptchaRetriesRejectedChallengeWithinBudget(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	waits := stubNWAFUCaptchaWait(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaNeed = true
		m.captchaPasswordRequired = true
		m.captchaVerifyRejectFirst = 1
	})
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("nwafuLogin should retry with a fresh challenge: %v", err)
	}
	if mock.captchaChallenges != 2 || mock.captchaVerifies != 2 || mock.captchaToSliderCalls != 2 {
		t.Fatalf("captcha calls toSlider=%d open=%d verify=%d, want 2/2/2", mock.captchaToSliderCalls, mock.captchaChallenges, mock.captchaVerifies)
	}
	if mock.passwordPosts != 1 || mock.captchaAcceptedExecution != "e1s1" {
		t.Fatalf("password posts=%d accepted exec=%q, want 1/e1s1 (no password rejection occurred)", mock.passwordPosts, mock.captchaAcceptedExecution)
	}
	if len(mock.captchaPayloads) != 2 || strings.Join(mock.captchaPayloadCases, ",") != "case1,case2" {
		t.Fatalf("decrypted payload cases = %v, want [case1 case2]", mock.captchaPayloadCases)
	}
	if got, want := nwafuMockSliderMoveLength(t, mock.captchaPayloads[0]), 234.0*280.0/590.0; got != want {
		t.Fatalf("first challenge moveLength = %.15f, want %.15f", got, want)
	}
	if got, want := nwafuMockSliderMoveLength(t, mock.captchaPayloads[1]), 215.0*280.0/590.0; got != want {
		t.Fatalf("second challenge moveLength = %.15f, want %.15f", got, want)
	}
	if len(*waits) != 2 || (*waits)[0] != nwafuMockSliderWaitSum(t, mock.captchaPayloads[0]) ||
		(*waits)[1] != nwafuMockSliderWaitSum(t, mock.captchaPayloads[1]) {
		t.Fatalf("captcha waits = %v, want one sum(c) wait per challenge", *waits)
	}
}

func TestNWAFUCaptchaFailureIsBounded(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	saved := 0
	stubWpsStorageSave(t, func(driver.Driver) { saved++ })
	waits := stubNWAFUCaptchaWait(t)
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "2")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaNeed = true
		m.captchaPasswordRequired = true
		m.captchaVerifyRejectFirst = -1
	})
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded despite every slider verification being rejected")
	}
	for _, want := range []string{"after 1 attempt(s)", "cas-captcha", "failed after 2 attempt(s)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if mock.captchaChallenges != 2 || mock.captchaVerifies != 2 || mock.captchaToSliderCalls != 2 {
		t.Fatalf("captcha calls toSlider=%d open=%d verify=%d, want 2/2/2 (bounded)", mock.captchaToSliderCalls, mock.captchaChallenges, mock.captchaVerifies)
	}
	if mock.passwordPosts != 0 || mock.totpSubmissions != 0 || mock.passportLogins != 0 {
		t.Fatalf("password=%d totp=%d passport=%d, want 0/0/0", mock.passwordPosts, mock.totpSubmissions, mock.passportLogins)
	}
	if len(*waits) != 2 {
		t.Fatalf("captcha waits = %v, want 2", *waits)
	}
	if saved != 0 || d.cookieHeader() != "" {
		t.Fatalf("failed captcha login published state: saved=%d cookie=%q", saved, d.cookieHeader())
	}
}

func TestNWAFULoginCaptchaDisabledFailsClearly(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	t.Setenv(nwafuCaptchaSliderEnv, "off")
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaNeed = true
		m.captchaPasswordRequired = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded with automatic captcha solving disabled")
	}
	for _, want := range []string{"after 1 attempt(s)", "cas-captcha", "automatic solving is disabled"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
	if mock.captchaChallenges != 0 || mock.captchaToSliderCalls != 0 || mock.passwordPosts != 0 {
		t.Fatalf("captcha open=%d toSlider=%d password=%d, want 0/0/0", mock.captchaChallenges, mock.captchaToSliderCalls, mock.passwordPosts)
	}
	if mock.captchaChecks != 1 {
		t.Fatalf("checkNeedCaptcha calls = %d, want 1", mock.captchaChecks)
	}
}

func TestNWAFUAutoReloginWithSliderCaptcha(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	waits := stubNWAFUCaptchaWait(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaNeed = true
		m.captchaPasswordRequired = true
	})
	addition := nwafuMockCreds()
	addition.Mode = "Personal"
	d := &Wps{
		Addition: addition,
		login:    &loginState{},
		client:   resty.New().SetTransport(tr),
	}
	d.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d.enableNWAFUAutoRelogin()

	groups, err := d.getGroups(context.Background())
	if err != nil {
		t.Fatalf("getGroups after automatic captcha re-login: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "MockPersonal" {
		t.Fatalf("groups = %+v", groups)
	}
	passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
	if mock.count(passport) != 1 {
		t.Fatalf("passport login count = %d, want 1", mock.count(passport))
	}
	if mock.groupsCalls != 2 {
		t.Fatalf("groups calls = %d, want 2 (401 then retried with fresh cookie)", mock.groupsCalls)
	}
	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("cookie not replaced after 401: %q", d.cookieHeader())
	}
	if mock.captchaChallenges != 1 || mock.captchaVerifies != 1 || mock.captchaToSliderCalls != 1 {
		t.Fatalf("captcha calls toSlider=%d open=%d verify=%d, want 1/1/1 during re-login",
			mock.captchaToSliderCalls, mock.captchaChallenges, mock.captchaVerifies)
	}
	if mock.passwordPosts != 1 || mock.captchaAcceptedExecution != "e1s1" {
		t.Fatalf("password posts=%d accepted exec=%q, want 1/e1s1", mock.passwordPosts, mock.captchaAcceptedExecution)
	}
	if len(*waits) != 1 {
		t.Fatalf("captcha waits = %v, want one during re-login", *waits)
	}
}

func TestNWAFUCaptchaTraceLogsMetadataWithoutCredentials(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	stubNWAFUCaptchaWait(t)
	t.Setenv(nwafuCaptchaTraceEnv, "1")

	previousOut := log.StandardLogger().Out
	previousLevel := log.GetLevel()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetLevel(log.InfoLevel)
	t.Cleanup(func() {
		log.SetOutput(previousOut)
		log.SetLevel(previousLevel)
	})

	_, _ = nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.captchaNeed = true
		m.captchaPasswordRequired = true
	})
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("traced captcha login: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"nwafu-captcha: hole x=234 y=152", "moveLength=111.051", "verify errorCode=1 errorMsg=success"} {
		if !strings.Contains(out, want) {
			t.Errorf("trace output missing %q; got: %s", want, out)
		}
	}
	for _, secret := range []string{nwafuMockUsername, nwafuMockPassword, nwafuMockTOTP} {
		if strings.Contains(out, secret) {
			t.Errorf("trace output leaked credential %q: %s", secret, out)
		}
	}
}
