package wps

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/go-resty/resty/v2"
)

func wpsRenewalStarted(d *Wps) bool {
	d.renewMu.Lock()
	defer d.renewMu.Unlock()
	return d.renewCancel != nil && d.renewDone != nil
}

func wpsEmailCredsAddition() Addition {
	return Addition{
		WPSEmail:    wpsEmailMockAddress,
		WPSPassword: wpsEmailMockPassword,
		Mode:        "Business",
	}
}

func assertWPSEmailSession(t *testing.T, d *Wps) {
	t.Helper()
	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("cookie = %q, want helper session wps_sid", d.cookieHeader())
	}
	if d.login == nil || d.login.Result != "ok" || d.login.UserID != 1662033382 {
		t.Fatalf("login state = %+v, want ok/1662033382", d.login)
	}
}

// TestWPSEmailInitCredentialOnlyViaSubprocessHelper is the end-to-end
// credential-only path: no Cookie, credentials and helper location from the
// environment, the real helper subprocess contract (fake process), islogin
// verification, persistence and session renewal.
func TestWPSEmailInitCredentialOnlyViaSubprocessHelper(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	exe, logPath := stubWPSFakeEmailHelperEnv(t)
	t.Setenv("WPS_EMAIL", wpsEmailMockAddress)
	t.Setenv("WPS_PASSWORD", wpsEmailMockPassword)
	t.Setenv("WPS_EMAIL_HELPER", exe)
	stubWPSEmailTestTimings(t)
	mock, tr := nwafuMockTransport(t)
	stubNWAFURestyClient(t, tr)
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })

	d := &Wps{Addition: Addition{Mode: "Business"}}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init with WPS email/password only: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })

	assertWPSEmailSession(t, d)
	if !strings.Contains(d.cookieHeader(), "exp=64800") {
		t.Fatalf("grant_token rotation was not persisted: %q", d.cookieHeader())
	}
	invocations := readWPSFakeEmailInvocations(t, logPath)
	if len(invocations) != 1 {
		t.Fatalf("helper invocations = %d, want 1", len(invocations))
	}
	if !invocations[0].EmailOK || !invocations[0].PasswordOK {
		t.Fatalf("helper got wrong credentials env: %+v", invocations[0])
	}
	if got := mock.count(&http.Request{Method: http.MethodGet, Host: "account.kdocs.cn", URL: mustURL("/api/v3/islogin")}); got != 2 {
		t.Fatalf("kdocs islogin calls = %d, want 2 (helper verify + Init check)", got)
	}
	if got := mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}); got != 1 {
		t.Fatalf("grant_token calls = %d, want 1", got)
	}
	if got := mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}); got != 0 {
		t.Fatalf("NWAFU passport login calls = %d, want 0", got)
	}
	if saves.Load() < 2 {
		t.Fatalf("storage saves = %d, want at least 2 (helper session + grant rotation)", saves.Load())
	}
	if !wpsRenewalStarted(d) {
		t.Fatal("renewal scheduler was not started after WPS email login")
	}
}

func TestWPSEmailInitHelperFieldPath(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	exe, logPath := stubWPSFakeEmailHelperEnv(t)
	stubWPSEmailTestTimings(t)
	mock, tr := nwafuMockTransport(t)
	stubNWAFURestyClient(t, tr)
	stubNoopWpsStorageSave(t)

	addition := wpsEmailCredsAddition()
	addition.WPSEmailHelper = exe
	d := &Wps{Addition: addition}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init with wps_email_helper field: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	assertWPSEmailSession(t, d)
	if invocations := readWPSFakeEmailInvocations(t, logPath); len(invocations) != 1 {
		t.Fatalf("helper invocations = %d, want 1", len(invocations))
	}
	if mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}) != 0 {
		t.Fatal("NWAFU login was called for native email credentials")
	}
}

func TestWPSEmailInitExpiredCookieFallsBackToHelper(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })
	stubNWAFURestyClient(t, tr)
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return wpsEmailSuccessResult(), nil
	})

	addition := wpsEmailCredsAddition()
	addition.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d := &Wps{Addition: addition}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init with expired cookie + email credentials: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })

	assertWPSEmailSession(t, d)
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1", calls.Load())
	}
	kdocs := &http.Request{Method: http.MethodGet, Host: "account.kdocs.cn", URL: mustURL("/api/v3/islogin")}
	grant := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}
	passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
	if got := mock.count(kdocs); got != 3 {
		t.Fatalf("kdocs islogin calls = %d, want 3 (expired check + helper verify + post-login recheck)", got)
	}
	if mock.count(grant) != 1 || mock.count(passport) != 0 {
		t.Fatalf("grant_token=%d passport=%d, want 1/0", mock.count(grant), mock.count(passport))
	}
	if saves.Load() < 1 {
		t.Fatal("helper session was not persisted")
	}
	if !wpsRenewalStarted(d) {
		t.Fatal("renewal scheduler was not started after fallback email login")
	}
}

func TestWPSEmailInitValidCookieRefreshFailureFallsBackToHelper(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })
	stubNWAFURestyClient(t, tr)
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return wpsEmailSuccessResult(), nil
	})

	addition := wpsEmailCredsAddition()
	addition.Cookie = "wps_sid=" + nwafuMockWPSID + "; exp=259200; nexp=129600"
	d := &Wps{Addition: addition}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init with valid cookie + email credentials and grant failure: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })

	assertWPSEmailSession(t, d)
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1", calls.Load())
	}
	if got := mock.count(&http.Request{Method: http.MethodGet, Host: "account.kdocs.cn", URL: mustURL("/api/v3/islogin")}); got != 2 {
		t.Fatalf("kdocs islogin calls = %d, want 2 (initial check + helper verify)", got)
	}
	if got := mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}); got != 1 {
		t.Fatalf("grant_token calls = %d, want 1", got)
	}
	if saves.Load() < 1 {
		t.Fatal("helper session was not persisted")
	}
	if !wpsRenewalStarted(d) {
		t.Fatal("renewal scheduler was not started")
	}
}

func TestWPSEmailInitValidCookieDoesNotInvokeHelper(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	mock, tr := nwafuMockTransport(t)
	stubNWAFURestyClient(t, tr)
	stubNoopWpsStorageSave(t)
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return nil, errors.New("helper must not be called when the cookie is valid")
	})

	addition := wpsEmailCredsAddition()
	addition.Cookie = "wps_sid=" + nwafuMockWPSID + "; exp=259200; nexp=129600"
	d := &Wps{Addition: addition}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	if calls.Load() != 0 {
		t.Fatalf("helper invocations = %d, want 0", calls.Load())
	}
	if got := mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}); got != 1 {
		t.Fatalf("grant_token calls = %d, want 1", got)
	}
	assertWPSEmailSession(t, d)
}

func TestWPSEmailInitPartialCredentials(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	for name, addition := range map[string]Addition{
		"email only":    {WPSEmail: wpsEmailMockAddress},
		"password only": {WPSPassword: wpsEmailMockPassword},
	} {
		t.Run(name, func(t *testing.T) {
			d := &Wps{Addition: addition}
			err := d.Init(context.Background())
			if err == nil || !strings.Contains(err.Error(), "wps email credentials incomplete") {
				t.Fatalf("Init error = %v, want wps email credentials incomplete", err)
			}
			if d.client != nil {
				t.Fatal("client created despite invalid configuration")
			}
		})
	}
}

func TestWPSEmailInitHelperFailure(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	mock, tr := nwafuMockTransport(t)
	stubNWAFURestyClient(t, tr)
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return nil, errors.New("simulated helper exploded")
	})

	d := &Wps{Addition: wpsEmailCredsAddition()}
	err := d.Init(context.Background())
	if err == nil || !strings.Contains(err.Error(), "failed to log in with WPS email/password") || !strings.Contains(err.Error(), "simulated helper exploded") {
		t.Fatalf("Init error = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1", calls.Load())
	}
	if d.cookieHeader() != "" {
		t.Fatalf("cookie = %q, want empty after failed login", d.cookieHeader())
	}
	if saves.Load() != 0 {
		t.Fatalf("storage saves = %d, want 0", saves.Load())
	}
	if wpsRenewalStarted(d) {
		t.Fatal("scheduler started after failed Init")
	}
	if mock.totalCalls() != 0 {
		t.Fatalf("unexpected HTTP calls after helper failure: %v", mock.sequence)
	}
}

func TestWPSEmailInitExpiredCookieHelperFailure(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })
	stubNWAFURestyClient(t, tr)
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return nil, errors.New("simulated helper exploded")
	})

	addition := wpsEmailCredsAddition()
	addition.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d := &Wps{Addition: addition}
	err := d.Init(context.Background())
	if err == nil || !strings.Contains(err.Error(), "failed to renew session") || !strings.Contains(err.Error(), "WPS email/password login failed") {
		t.Fatalf("Init error = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1", calls.Load())
	}
	if got := d.cookieHeader(); got != "wps_sid=expired; exp=0; nexp=0" {
		t.Fatalf("cookie = %q, want original expired cookie preserved", got)
	}
	if saves.Load() != 0 {
		t.Fatalf("storage saves = %d, want 0", saves.Load())
	}
	if wpsRenewalStarted(d) {
		t.Fatal("scheduler started after failed Init")
	}
	if got := mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}); got != 0 {
		t.Fatalf("NWAFU passport calls = %d, want 0", got)
	}
}

func TestWPSEmailPrecedenceOverNWAFU(t *testing.T) {
	t.Run("native email wins when both are configured", func(t *testing.T) {
		clearWPSNativeCredentialEnv(t)
		stubWPSEmailTestTimings(t)
		mock, tr := nwafuMockTransport(t)
		stubNWAFURestyClient(t, tr)
		stubNoopWpsStorageSave(t)
		calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
			return wpsEmailSuccessResult(), nil
		})
		addition := nwafuMockCreds()
		addition.WPSEmail = wpsEmailMockAddress
		addition.WPSPassword = wpsEmailMockPassword
		d := &Wps{Addition: addition}
		if err := d.Init(context.Background()); err != nil {
			t.Fatalf("Init with both credential sets: %v", err)
		}
		t.Cleanup(func() { _ = d.Drop(context.Background()) })
		assertWPSEmailSession(t, d)
		if calls.Load() != 1 {
			t.Fatalf("helper invocations = %d, want 1", calls.Load())
		}
		passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
		if got := mock.count(passport); got != 0 {
			t.Fatalf("NWAFU passport login calls = %d, want 0", got)
		}
		if mock.hasCall("GET account.wps.cn /p/oauth/url") {
			t.Fatal("NWAFU SSO flow was started even though native email credentials are configured")
		}
	})
	t.Run("email failure does not fall back to NWAFU", func(t *testing.T) {
		clearWPSNativeCredentialEnv(t)
		stubWPSEmailTestTimings(t)
		mock, tr := nwafuMockTransport(t)
		stubNWAFURestyClient(t, tr)
		stubNoopWpsStorageSave(t)
		calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
			return nil, errors.New("email helper unavailable")
		})
		addition := nwafuMockCreds()
		addition.WPSEmail = wpsEmailMockAddress
		addition.WPSPassword = wpsEmailMockPassword
		d := &Wps{Addition: addition}
		err := d.Init(context.Background())
		if err == nil || !strings.Contains(err.Error(), "WPS email/password login failed") {
			t.Fatalf("Init error = %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("helper invocations = %d, want 1", calls.Load())
		}
		if mock.hasCall("GET account.wps.cn /p/oauth/url") || mock.hasCall("POST account.wps.cn /passport/secure/api/login") {
			t.Fatalf("NWAFU fallback ran despite native email precedence: %v", mock.sequence)
		}
	})
}

func TestWPSEmailVerifyFailureRestoresPreviousCookie(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	var seenCookie string
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenCookie = req.Header.Get("Cookie")
		return jsonHTTPResponse(req, http.StatusUnauthorized, `{"result":"userNotLogin","msg":"session expired"}`), nil
	})
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })
	stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return &wpsEmailLoginResult{Cookie: "wps_sid=helper-session; exp=259200", UserID: 7, LoginMode: "email:mock"}, nil
	})
	d := &Wps{
		Addition: wpsEmailCredsAddition(),
		login:    &loginState{},
		client:   resty.New().SetTransport(transport),
	}
	d.Cookie = "wps_sid=previous-working-session"
	_, err := d.wpsEmailLogin(context.Background())
	if err == nil || !strings.Contains(err.Error(), "verify WPS email login session") {
		t.Fatalf("wpsEmailLogin error = %v, want verification failure", err)
	}
	if !strings.Contains(seenCookie, "wps_sid=helper-session") {
		t.Fatalf("islogin was not verified with the helper cookie: %q", seenCookie)
	}
	if got := d.cookieHeader(); got != "wps_sid=previous-working-session" {
		t.Fatalf("cookie = %q, want previous cookie restored", got)
	}
	if saves.Load() != 0 {
		t.Fatalf("storage saves = %d, want 0 after failed verification", saves.Load())
	}
}

func TestWPSEmailAutoReloginOn401(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, tr := nwafuMockTransport(t)

	addition := wpsEmailCredsAddition()
	addition.Mode = "Personal"
	d := &Wps{
		Addition: addition,
		login:    &loginState{},
		client:   resty.New().SetTransport(tr),
	}
	d.Cookie = "wps_sid=expired; exp=0; nexp=0"
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return wpsEmailSuccessResult(), nil
	})
	d.enableAutoRelogin()

	groups, err := d.getGroups(context.Background())
	if err != nil {
		t.Fatalf("getGroups after automatic WPS email re-login: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "MockPersonal" {
		t.Fatalf("groups = %+v", groups)
	}
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1", calls.Load())
	}
	if mock.groupsCalls != 2 {
		t.Fatalf("groups calls = %d, want 2 (401 then retried with helper session)", mock.groupsCalls)
	}
	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("cookie not replaced after 401: %q", d.cookieHeader())
	}
}

func TestWPSEmailAutoReloginStopsWhenHelperFails(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, tr := nwafuMockTransport(t)

	addition := wpsEmailCredsAddition()
	addition.Mode = "Personal"
	d := &Wps{
		Addition: addition,
		login:    &loginState{},
		client:   resty.New().SetTransport(tr),
	}
	d.Cookie = "wps_sid=expired; exp=0; nexp=0"
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return nil, errors.New("simulated helper failure")
	})
	d.enableAutoRelogin()
	_, err := d.getGroups(context.Background())
	if err == nil {
		t.Fatal("getGroups succeeded despite 401 and failed helper")
	}
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want exactly 1 (no retry loop)", calls.Load())
	}
	if mock.groupsCalls != 1 {
		t.Fatalf("groups calls = %d, want 1 (retry condition declined after failed helper)", mock.groupsCalls)
	}
	if got := d.cookieHeader(); got != "wps_sid=expired; exp=0; nexp=0" {
		t.Fatalf("cookie = %q, want stale cookie preserved", got)
	}
}

func TestWPSEmailAutoReloginSkipsConcurrentDuplicate(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })
	_, tr := nwafuMockTransport(t)

	d := &Wps{
		Addition: wpsEmailCredsAddition(),
		login:    &loginState{},
		client:   resty.New().SetTransport(tr),
	}
	d.Cookie = "wps_sid=stale"
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls *atomic.Int32
	calls = stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		if calls.Load() == 1 {
			close(entered)
		}
		<-release
		return wpsEmailSuccessResult(), nil
	})

	type outcome struct {
		delay time.Duration
		err   error
	}
	results := make(chan outcome, 2)
	for i := 0; i < 2; i++ {
		go func() {
			delay, err := d.wpsEmailRelogin(context.Background(), "wps_sid=stale")
			results <- outcome{delay: delay, err: err}
		}()
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("helper invocation did not start")
	}
	time.Sleep(30 * time.Millisecond)
	close(release)
	for i := 0; i < 2; i++ {
		select {
		case res := <-results:
			if res.err != nil {
				t.Fatalf("wpsEmailRelogin error: %v", res.err)
			}
			if res.delay <= 0 {
				t.Fatalf("wpsEmailRelogin delay = %s, want positive", res.delay)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for wpsEmailRelogin")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1 (second goroutine should reuse the fresh cookie)", calls.Load())
	}
	if saves.Load() != 1 {
		t.Fatalf("storage saves = %d, want 1", saves.Load())
	}
	if got := d.cookieHeader(); got != wpsEmailMockCookie {
		t.Fatalf("cookie = %q, want helper cookie %q", got, wpsEmailMockCookie)
	}
}

func TestWPSEmailRenewalLoopReloginsAfterGrantTokenFailure(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })

	d := &Wps{Addition: wpsEmailCredsAddition(), login: &loginState{}}
	d.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d.client = resty.New().SetTransport(tr)
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return wpsEmailSuccessResult(), nil
	})
	d.startRenewal(10 * time.Millisecond)
	defer d.stopRenewal()

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for renewal-loop WPS email re-login; calls=%v", mock.sequence)
		}
		time.Sleep(5 * time.Millisecond)
	}
	grant := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}
	passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
	if mock.count(grant) != 1 || mock.count(passport) != 0 {
		t.Fatalf("grant_token=%d passport=%d, want 1/0", mock.count(grant), mock.count(passport))
	}
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1", calls.Load())
	}
	stopped := make(chan struct{})
	go func() {
		d.stopRenewal()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stopRenewal did not return after automatic email re-login")
	}
	before := mock.totalCalls()
	time.Sleep(80 * time.Millisecond)
	if after := mock.totalCalls(); after != before {
		t.Fatalf("renewal loop kept running after stop: calls %d -> %d", before, after)
	}
}

func TestWPSEmailRenewalLoopBacksOffWhenHelperFails(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })

	d := &Wps{Addition: wpsEmailCredsAddition(), login: &loginState{}}
	d.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d.client = resty.New().SetTransport(tr)
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return nil, errors.New("simulated helper failure")
	})
	d.startRenewal(10 * time.Millisecond)
	defer d.stopRenewal()

	grant := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}
	deadline := time.Now().Add(3 * time.Second)
	for calls.Load() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for failed helper invocation; grant=%d", mock.count(grant))
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("helper invocations = %d, want 1 before backoff expires", calls.Load())
	}
	if mock.count(grant) != 1 {
		t.Fatalf("grant_token calls = %d, want 1 while backed off", mock.count(grant))
	}
	stopped := make(chan struct{})
	go func() {
		d.stopRenewal()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stopRenewal hung after failed email re-login")
	}
}

func TestWPSEmailLoginRetriesAreBounded(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	stubWPSEmailTestTimings(t)
	t.Run("failure uses the configured bound", func(t *testing.T) {
		previous := wpsEmailLoginMaxAttempts
		wpsEmailLoginMaxAttempts = 2
		t.Cleanup(func() { wpsEmailLoginMaxAttempts = previous })
		calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
			return nil, errors.New("transient helper error")
		})
		d := &Wps{Addition: wpsEmailCredsAddition()}
		_, err := d.wpsEmailLogin(context.Background())
		if err == nil || !strings.Contains(err.Error(), "failed after 2 attempt(s)") || !strings.Contains(err.Error(), "transient helper error") {
			t.Fatalf("wpsEmailLogin error = %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("helper invocations = %d, want 2", calls.Load())
		}
	})
	t.Run("second attempt can succeed", func(t *testing.T) {
		previous := wpsEmailLoginMaxAttempts
		wpsEmailLoginMaxAttempts = 2
		t.Cleanup(func() { wpsEmailLoginMaxAttempts = previous })
		_, tr := nwafuMockTransport(t)
		stubNoopWpsStorageSave(t)
		var calls atomic.Int32
		stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
			if calls.Add(1) == 1 {
				return nil, errors.New("transient helper error")
			}
			return wpsEmailSuccessResult(), nil
		})
		d := &Wps{Addition: wpsEmailCredsAddition(), login: &loginState{}, client: resty.New().SetTransport(tr)}
		d.Cookie = "wps_sid=old"
		delay, err := d.wpsEmailLogin(context.Background())
		if err != nil {
			t.Fatalf("wpsEmailLogin retry: %v", err)
		}
		if delay <= 0 {
			t.Fatalf("delay = %s, want positive", delay)
		}
		if calls.Load() != 2 {
			t.Fatalf("helper invocations = %d, want 2", calls.Load())
		}
		if got := d.cookieHeader(); got != wpsEmailMockCookie {
			t.Fatalf("cookie = %q, want helper cookie", got)
		}
	})
}

func TestWPSEmailReloginHonorsCancelledContext(t *testing.T) {
	clearWPSNativeCredentialEnv(t)
	calls := stubWPSNativeLoginAttempt(t, func(ctx context.Context, email, password, helper string, headed bool) (*wpsEmailLoginResult, error) {
		return nil, errors.New("should not be called")
	})
	d := &Wps{Addition: wpsEmailCredsAddition()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.wpsEmailLogin(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wpsEmailLogin error = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("helper invocations = %d, want 0 for cancelled context", calls.Load())
	}
}
