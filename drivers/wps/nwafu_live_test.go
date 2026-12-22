package wps

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/pkg/cookie"
	"github.com/go-resty/resty/v2"
)

// TestNWAFULiveLogin exercises the real account.wps.cn + authserver.nwafu.edu.cn
// flow when live credentials are supplied through the environment. Secrets are
// never stored in the repository.
//
//	WPS_NWAFU_LIVE=1 NWAFU_LIVE_USERNAME=... NWAFU_LIVE_PASSWORD=... NWAFU_LIVE_TOTP_SECRET=... \
//	  go test ./drivers/wps -run TestNWAFULiveLogin -v -count=1
func TestNWAFULiveLogin(t *testing.T) {
	if os.Getenv("WPS_NWAFU_LIVE") != "1" {
		t.Skip("set WPS_NWAFU_LIVE=1 and NWAFU_LIVE_USERNAME/NWAFU_LIVE_PASSWORD/NWAFU_LIVE_TOTP_SECRET to run")
	}
	username := os.Getenv("NWAFU_LIVE_USERNAME")
	password := os.Getenv("NWAFU_LIVE_PASSWORD")
	secret := os.Getenv("NWAFU_LIVE_TOTP_SECRET")
	if username == "" || password == "" || secret == "" {
		t.Fatal("NWAFU_LIVE_USERNAME, NWAFU_LIVE_PASSWORD and NWAFU_LIVE_TOTP_SECRET are required")
	}
	stubWpsStorageSave(t, func(driver.Driver) {})

	d := &Wps{Addition: Addition{
		NWAFUUsername:   username,
		NWAFUPassword:   password,
		NWAFUTOTPSecret: secret,
		Mode:            "Business",
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	delay, err := d.nwafuLogin(ctx)
	if err != nil {
		t.Fatalf("nwafuLogin: %v", err)
	}
	cookies := cookie.Parse(d.cookieHeader())
	names := make([]string, 0, len(cookies))
	values := make(map[string]string, len(cookies))
	for _, c := range cookies {
		names = append(names, c.Name)
		values[c.Name] = c.Value
	}
	t.Logf("captured %d cookies: %s; renewal delay=%s", len(cookies), strings.Join(names, ","), delay)
	for _, want := range []string{"wps_sid", "kso_sid", "rtk", "rtk_p", "itk", "exp", "nexp", "csrf"} {
		if values[want] == "" {
			t.Errorf("expected cookie %s is missing from the captured header", want)
		}
	}
	if strings.Contains(d.cookieHeader(), "CASTGC") || strings.Contains(d.cookieHeader(), "JSESSIONID") {
		t.Errorf("campus CAS cookies leaked into the WPS cookie header")
	}

	// Verify the session the same way both consumers do: account.kdocs.cn (the
	// OpenList driver's islogin endpoint) and account.wps.cn (used by the
	// direct login verification itself), then read the drive groups.
	d.client = resty.New()
	d.login = &loginState{}
	resp, err := d.request(ctx).SetResult(d.login).Get("https://account.kdocs.cn/api/v3/islogin")
	if err != nil {
		t.Fatalf("kdocs islogin request: %v", err)
	}
	t.Logf("kdocs islogin: HTTP %d %s", resp.StatusCode(), resp.String())
	if !resp.IsSuccess() || d.login.Result != "ok" {
		t.Errorf("kdocs islogin did not accept the NWAFU session: HTTP %d %s", resp.StatusCode(), resp.String())
	}
	t.Logf("login state: userid=%d companyid=%d is_company=%v", d.login.UserID, d.login.CompanyID, d.login.IsCompanyAccount)

	wpsResp, err := d.request(ctx).Get("https://account.wps.cn/api/v3/islogin")
	if err != nil {
		t.Fatalf("account.wps.cn islogin request: %v", err)
	}
	t.Logf("account.wps.cn islogin: HTTP %d %s", wpsResp.StatusCode(), wpsResp.String())
	if !wpsResp.IsSuccess() || !strings.Contains(wpsResp.String(), `"result":"ok"`) {
		t.Errorf("account.wps.cn islogin did not accept the NWAFU session")
	}

	groups, err := d.getGroups(ctx)
	if err != nil {
		t.Errorf("getGroups with the NWAFU session: %v", err)
	}
	groupNames := make([]string, 0, len(groups))
	for _, g := range groups {
		groupNames = append(groupNames, g.Name)
	}
	t.Logf("drive groups: %v", groupNames)

	// Observe whether the regular grant_token renewal works for a NWAFU SSO
	// session as well; the driver still falls back to a full NWAFU login when
	// this renewal fails.
	refreshDelay, refreshErr := d.refreshSession(ctx)
	t.Logf("grant_token refresh after NWAFU login: delay=%s err=%v", refreshDelay, refreshErr)
	if refreshErr == nil {
		after, err := d.request(ctx).Get("https://account.kdocs.cn/api/v3/islogin")
		if err != nil {
			t.Errorf("islogin after grant_token refresh: %v", err)
		} else {
			t.Logf("islogin after grant_token refresh: HTTP %d %s", after.StatusCode(), after.String())
		}
	}

	// Exercise the real driver entry point with credentials only: no Cookie in
	// the Addition. Init must perform the full login, load the login state and
	// start the renewal scheduler.
	previousClientFactory := newWpsRestyClient
	newWpsRestyClient = func() *resty.Client { return resty.New() }
	t.Cleanup(func() { newWpsRestyClient = previousClientFactory })
	credOnly := &Wps{Addition: Addition{
		NWAFUUsername:   username,
		NWAFUPassword:   password,
		NWAFUTOTPSecret: secret,
		Mode:            "Business",
	}}
	if err := credOnly.Init(ctx); err != nil {
		t.Errorf("Init with NWAFU credentials only: %v", err)
	} else {
		t.Logf("Init credential-only: login state userid=%d companyid=%d is_company=%v; cookies=%d; cookie has wps_sid=%v",
			credOnly.login.UserID, credOnly.login.CompanyID, credOnly.login.IsCompanyAccount,
			len(cookie.Parse(credOnly.cookieHeader())), strings.Contains(credOnly.cookieHeader(), "wps_sid="))
		if err := credOnly.Drop(context.Background()); err != nil {
			t.Errorf("Drop: %v", err)
		}
	}
}

// TestNWAFULiveCaptchaLogin performs exactly one real NWAFU -> WPS login and
// verifies the resulting session. Run it with NWAFU_CAPTCHA_FORCE=1 to force
// the built-in pure-Go slider solver even when checkNeedCaptcha says false,
// which is how the live captcha path was verified without burning a wrong
// password attempt. NWAFU_CAPTCHA_TRACE=1 logs the detected hole/score,
// moveLength, wait time and verifySliderCaptcha result (never credentials).
//
//	WPS_NWAFU_LIVE_CAPTCHA=1 NWAFU_LIVE_USERNAME=... NWAFU_LIVE_PASSWORD=... \
//	  NWAFU_LIVE_TOTP_SECRET=... NWAFU_CAPTCHA_FORCE=1 NWAFU_CAPTCHA_TRACE=1 \
//	  go test ./drivers/wps -run TestNWAFULiveCaptchaLogin -v -count=1 -timeout 5m
func TestNWAFULiveCaptchaLogin(t *testing.T) {
	if os.Getenv("WPS_NWAFU_LIVE_CAPTCHA") != "1" {
		t.Skip("set WPS_NWAFU_LIVE_CAPTCHA=1 and NWAFU_LIVE_USERNAME/NWAFU_LIVE_PASSWORD/NWAFU_LIVE_TOTP_SECRET to run")
	}
	username := os.Getenv("NWAFU_LIVE_USERNAME")
	password := os.Getenv("NWAFU_LIVE_PASSWORD")
	secret := os.Getenv("NWAFU_LIVE_TOTP_SECRET")
	if username == "" || password == "" || secret == "" {
		t.Fatal("NWAFU_LIVE_USERNAME, NWAFU_LIVE_PASSWORD and NWAFU_LIVE_TOTP_SECRET are required")
	}
	stubWpsStorageSave(t, func(driver.Driver) {})

	d := &Wps{Addition: Addition{
		NWAFUUsername:   username,
		NWAFUPassword:   password,
		NWAFUTOTPSecret: secret,
		Mode:            "Business",
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	delay, err := d.nwafuLogin(ctx)
	if err != nil {
		t.Fatalf("nwafuLogin with slider captcha: %v", err)
	}
	cookies := cookie.Parse(d.cookieHeader())
	names := make([]string, 0, len(cookies))
	values := make(map[string]string, len(cookies))
	for _, c := range cookies {
		names = append(names, c.Name)
		values[c.Name] = c.Value
	}
	t.Logf("captcha login succeeded; captured %d cookies: %s; renewal delay=%s", len(cookies), strings.Join(names, ","), delay)
	if values["wps_sid"] == "" {
		t.Fatalf("captured session is missing wps_sid (cookies: %s)", strings.Join(names, ","))
	}
	if strings.Contains(d.cookieHeader(), "CASTGC") || strings.Contains(d.cookieHeader(), "JSESSIONID") {
		t.Fatalf("CAS cookies leaked into the WPS cookie header")
	}
	// Confirm the captured session is accepted by the WPS account service.
	d.client = resty.New()
	d.login = &loginState{}
	resp, err := d.request(ctx).SetResult(d.login).Get("https://account.wps.cn/api/v3/islogin")
	if err != nil {
		t.Fatalf("account.wps.cn islogin request: %v", err)
	}
	t.Logf("account.wps.cn islogin after captcha login: HTTP %d %s", resp.StatusCode(), resp.String())
	if !resp.IsSuccess() || d.login.Result != "ok" {
		t.Fatalf("captured captcha-login session was not accepted by account.wps.cn: HTTP %d %s", resp.StatusCode(), resp.String())
	}
	t.Logf("login state: userid=%d companyid=%d is_company=%v", d.login.UserID, d.login.CompanyID, d.login.IsCompanyAccount)
}
