package wps

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	cookiepkg "github.com/OpenListTeam/OpenList/v4/pkg/cookie"
	"github.com/go-resty/resty/v2"
)

// TestWPSEmailLiveLogin exercises the real WPS native email/password flow
// through the bundled helper when live credentials are supplied through the
// environment. Secrets are never stored in the repository.
//
//	WPS_EMAIL_LIVE=1 WPS_EMAIL=... WPS_PASSWORD=... \
//	  go test ./drivers/wps -run '^TestWPSEmailLiveLogin$' -v -count=1
//
// The helper is auto-discovered from tools/wps-email-login (or WPS_EMAIL_HELPER).
// It needs Node.js >= 20 and system Chrome/Edge. The test performs exactly one
// helper login (Init); set WPS_EMAIL_LIVE_RELOGIN=1 to additionally force one
// runtime 401 and verify automatic helper re-login.
func TestWPSEmailLiveLogin(t *testing.T) {
	if os.Getenv("WPS_EMAIL_LIVE") != "1" {
		t.Skip("set WPS_EMAIL_LIVE=1 and WPS_EMAIL/WPS_PASSWORD to run the live WPS email/password login test")
	}
	email := strings.TrimSpace(os.Getenv("WPS_EMAIL"))
	password := os.Getenv("WPS_PASSWORD")
	if email == "" || password == "" {
		t.Fatal("WPS_EMAIL and WPS_PASSWORD are required for the live email/password login test")
	}
	stubWpsStorageSave(t, func(driver.Driver) {})
	previousClientFactory := newWpsRestyClient
	newWpsRestyClient = func() *resty.Client { return resty.New() }
	t.Cleanup(func() { newWpsRestyClient = previousClientFactory })

	previousAttempt := wpsEmailLoginAttemptFunc
	var helperCalls atomic.Int32
	wpsEmailLoginAttemptFunc = func(ctx context.Context, gotEmail, gotPassword, helper string, headed bool) (*wpsEmailLoginResult, error) {
		helperCalls.Add(1)
		started := time.Now()
		t.Logf("invoking WPS email login helper (attempt %d, headed=%v)...", helperCalls.Load(), headed)
		res, err := previousAttempt(ctx, gotEmail, gotPassword, helper, headed)
		if err != nil {
			t.Logf("helper failed after %s: %v", time.Since(started), err)
			return nil, err
		}
		t.Logf("helper succeeded in %s: userid=%d loginmode=%q cookie_bytes=%d", time.Since(started), res.UserID, res.LoginMode, len(res.Cookie))
		return res, nil
	}
	t.Cleanup(func() { wpsEmailLoginAttemptFunc = previousAttempt })

	d := &Wps{Addition: Addition{
		WPSEmail:       email,
		WPSPassword:    password,
		WPSEmailHelper: liveWPSEmailHelper(),
		Mode:           "Business",
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	started := time.Now()
	if err := d.Init(ctx); err != nil {
		t.Fatalf("Init with live WPS email/password: %v", err)
	}
	defer d.Drop(context.Background())
	t.Logf("Init with live WPS email/password succeeded in %s; helper invocations=%d", time.Since(started), helperCalls.Load())

	if helperCalls.Load() != 1 {
		t.Errorf("helper invocations during Init = %d, want 1 (helper should not be re-run when grant_token succeeds)", helperCalls.Load())
	}
	if d.login == nil || d.login.Result != "ok" || d.login.UserID == 0 {
		t.Fatalf("login state after live email Init = %+v", d.login)
	}
	cookies := cookiepkg.Parse(d.cookieHeader())
	values := make(map[string]string, len(cookies))
	names := make([]string, 0, len(cookies))
	for _, c := range cookies {
		names = append(names, c.Name)
		values[c.Name] = c.Value
	}
	t.Logf("captured %d cookies: %s; login userid=%d companyid=%d is_company=%v loginmode=%q",
		len(cookies), strings.Join(names, ","), d.login.UserID, d.login.CompanyID, d.login.IsCompanyAccount, d.login.LoginMode)
	for _, want := range []string{"wps_sid", "kso_sid", "rtk", "rtk_p", "itk", "csrf", "exp", "nexp"} {
		if values[want] == "" {
			t.Errorf("expected cookie %s is missing from the helper session", want)
		}
	}
	if strings.Contains(d.cookieHeader(), "CASTGC") || strings.Contains(d.cookieHeader(), "JSESSIONID") {
		t.Errorf("campus CAS cookies leaked into the WPS cookie header")
	}
	if !wpsRenewalStarted(d) {
		t.Error("renewal scheduler was not started after live email login")
	}

	wpsIsLogin, err := d.request(ctx).Get("https://account.wps.cn/api/v3/islogin")
	if err != nil {
		t.Errorf("account.wps.cn islogin after Init: %v", err)
	} else {
		t.Logf("account.wps.cn islogin after Init: HTTP %d %s", wpsIsLogin.StatusCode(), truncateForLog(wpsIsLogin.String(), 220))
		if !wpsIsLogin.IsSuccess() || !strings.Contains(wpsIsLogin.String(), `"result":"ok"`) {
			t.Errorf("account.wps.cn islogin rejected the helper session: HTTP %d %s", wpsIsLogin.StatusCode(), wpsIsLogin.String())
		}
	}
	kdocsIsLogin, err := d.request(ctx).Get("https://account.kdocs.cn/api/v3/islogin")
	if err != nil {
		t.Errorf("account.kdocs.cn islogin after Init: %v", err)
	} else {
		t.Logf("account.kdocs.cn islogin after Init: HTTP %d %s", kdocsIsLogin.StatusCode(), truncateForLog(kdocsIsLogin.String(), 220))
		if !kdocsIsLogin.IsSuccess() || !strings.Contains(kdocsIsLogin.String(), `"result":"ok"`) {
			t.Errorf("account.kdocs.cn islogin rejected the helper session: HTTP %d %s", kdocsIsLogin.StatusCode(), kdocsIsLogin.String())
		}
	}

	groups, err := d.getGroups(ctx)
	if err != nil {
		t.Errorf("getGroups with the live email session: %v", err)
	} else {
		groupNames := make([]string, 0, len(groups))
		for _, g := range groups {
			groupNames = append(groupNames, g.Name)
		}
		t.Logf("drive groups (%d): %v", len(groups), groupNames)
		if len(groups) == 0 {
			t.Error("live email session returned no drive groups")
		}
	}

	// The native email session uses path-scoped rtk/rtk_p/itk cookies and must
	// renew against account.wps.cn (the same endpoint the driver uses).
	refreshDelay, refreshErr := d.refreshSession(ctx)
	if refreshErr != nil {
		t.Errorf("grant_token refresh with the live email session: %v", refreshErr)
	} else {
		t.Logf("grant_token refresh with the live email session succeeded; next delay=%s", refreshDelay)
		after, err := d.request(ctx).Get("https://account.kdocs.cn/api/v3/islogin")
		if err != nil {
			t.Errorf("islogin after grant_token refresh: %v", err)
		} else if !after.IsSuccess() || !strings.Contains(after.String(), `"result":"ok"`) {
			t.Errorf("islogin rejected the session after grant_token refresh: HTTP %d %s", after.StatusCode(), after.String())
		} else {
			t.Logf("islogin after grant_token refresh: HTTP %d %s", after.StatusCode(), truncateForLog(after.String(), 200))
		}
	}

	if os.Getenv("WPS_EMAIL_LIVE_RELOGIN") != "1" {
		t.Log("WPS_EMAIL_LIVE_RELOGIN != 1; skipping forced runtime re-login")
		return
	}
	// Force the driver's runtime auth-expiry path: an invalid in-memory cookie
	// makes getGroups receive 401, the retry condition must invoke the helper
	// once and replay the request with the fresh session.
	d.cookieMu.Lock()
	d.Cookie = "wps_sid=invalid-live-test-cookie; exp=0; nexp=0"
	d.cookieMu.Unlock()
	reloginStart := time.Now()
	groups, err = d.getGroups(ctx)
	if err != nil {
		t.Fatalf("getGroups after forced invalid cookie (runtime re-login): %v", err)
	}
	t.Logf("forced runtime re-login succeeded in %s; helper invocations=%d; groups=%d", time.Since(reloginStart), helperCalls.Load(), len(groups))
	if helperCalls.Load() != 2 {
		t.Errorf("helper invocations after forced runtime re-login = %d, want 2 total", helperCalls.Load())
	}
	if !strings.Contains(d.cookieHeader(), "wps_sid=") || strings.Contains(d.cookieHeader(), "invalid-live-test-cookie") {
		t.Errorf("cookie was not replaced by runtime re-login")
	}
}

func truncateForLog(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// liveWPSEmailHelper returns WPS_EMAIL_HELPER when set, otherwise the
// repository helper relative to the test package directory. Auto-discovery
// only checks the executable-adjacent and working-directory locations, so a
// live test started from drivers/wps points at ../../tools explicitly.
func liveWPSEmailHelper() string {
	if helper := strings.TrimSpace(os.Getenv("WPS_EMAIL_HELPER")); helper != "" {
		return helper
	}
	abs, err := filepath.Abs(filepath.Join("..", "..", "tools", "wps-email-login"))
	if err != nil {
		return ""
	}
	if info, err := os.Stat(abs); err == nil && info.IsDir() {
		return abs
	}
	return ""
}
