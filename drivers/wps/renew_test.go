package wps

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/go-resty/resty/v2"
)

func stubWpsStorageSave(t *testing.T, fn func(driver.Driver)) {
	t.Helper()
	previous := saveWpsDriverStorage
	saveWpsDriverStorage = fn
	t.Cleanup(func() {
		saveWpsDriverStorage = previous
	})
}

func stubWpsRestyClient(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	previous := newWpsRestyClient
	newWpsRestyClient = func() *resty.Client {
		return resty.New().SetTransport(transport)
	}
	t.Cleanup(func() {
		newWpsRestyClient = previous
	})
}

func withSetCookies(resp *http.Response, setCookies ...string) *http.Response {
	if len(setCookies) > 0 {
		resp.Header["Set-Cookie"] = setCookies
	}
	return resp
}

func TestMergeResponseCookies(t *testing.T) {
	t.Run("rotates adds and removes cookies in place", func(t *testing.T) {
		existing := "cid=12345; exp=259200; kso_sid=old-kso; nexp=129600; wps_sid=old-wps; csrf=old-csrf"
		responseCookies := []*http.Cookie{
			{Name: "exp", Value: "64800", MaxAge: 64800},
			{Name: "kso_sid", Value: "new-kso", MaxAge: 64800},
			{Name: "csrf", MaxAge: -1},
			{Name: "nexp", Value: "64800", MaxAge: 64800},
			{Name: "extra", Value: "new-value", MaxAge: 64800},
		}
		got, changed := mergeResponseCookies(existing, responseCookies)
		want := "cid=12345;exp=64800;kso_sid=new-kso;nexp=64800;wps_sid=old-wps;extra=new-value"
		if !changed || got != want {
			t.Fatalf("mergeResponseCookies() = (%q, %v), want (%q, true)", got, changed, want)
		}
	})

	t.Run("adds a previously absent cookie", func(t *testing.T) {
		got, changed := mergeResponseCookies("cid=12345; _ku=1", []*http.Cookie{
			{Name: "exp", Value: "64800", MaxAge: 64800},
			{Name: "nexp", Value: "64800", MaxAge: 64800},
		})
		want := "cid=12345;_ku=1;exp=64800;nexp=64800"
		if !changed || got != want {
			t.Fatalf("mergeResponseCookies() = (%q, %v), want (%q, true)", got, changed, want)
		}
	})

	t.Run("removes empty session cookie", func(t *testing.T) {
		got, changed := mergeResponseCookies("cid=12345; wps_sid=old-wps", []*http.Cookie{
			{Name: "wps_sid", Value: "", MaxAge: 0},
		})
		if !changed || got != "cid=12345" {
			t.Fatalf("mergeResponseCookies() = (%q, %v), want (%q, true)", got, changed, "cid=12345")
		}
	})

	t.Run("unchanged values keep original header", func(t *testing.T) {
		existing := "cid=12345;exp=64800;nexp=64800"
		got, changed := mergeResponseCookies(existing, []*http.Cookie{
			{Name: "exp", Value: "64800", MaxAge: 64800},
			{Name: "nexp", Value: "64800", MaxAge: 64800},
		})
		if changed || got != existing {
			t.Fatalf("mergeResponseCookies() = (%q, %v), want (%q, false)", got, changed, existing)
		}
	})

	t.Run("ignores nil and unnamed cookies", func(t *testing.T) {
		existing := "cid=12345"
		got, changed := mergeResponseCookies(existing, []*http.Cookie{nil, {Value: "orphan"}})
		if changed || got != existing {
			t.Fatalf("mergeResponseCookies() = (%q, %v), want (%q, false)", got, changed, existing)
		}
	})
}

func TestRenewalDelay(t *testing.T) {
	tests := []struct {
		name    string
		cookies []*http.Cookie
		want    time.Duration
	}{
		{
			name: "server grant window",
			cookies: []*http.Cookie{
				{Name: "exp", Value: "64800", MaxAge: 64800},
				{Name: "nexp", Value: "64800", MaxAge: 64800},
			},
			want: 18 * time.Hour,
		},
		{
			name: "nexp drives native nearExpire schedule",
			cookies: []*http.Cookie{
				{Name: "exp", Value: "3600", MaxAge: 3600},
				{Name: "nexp", Value: "7200", MaxAge: 64800},
			},
			want: 2 * time.Hour,
		},
		{
			name: "falls back to exp when nexp is missing or invalid",
			cookies: []*http.Cookie{
				{Name: "exp", Value: "3600"},
				{Name: "nexp", Value: "not-a-number"},
			},
			want: time.Hour,
		},
		{
			name: "native minimum refresh interval is 30 seconds",
			cookies: []*http.Cookie{
				{Name: "nexp", Value: "5"},
			},
			want: 30 * time.Second,
		},
		{
			name: "native interval exactly 30 seconds",
			cookies: []*http.Cookie{
				{Name: "nexp", Value: "30"},
			},
			want: 30 * time.Second,
		},
		{
			name: "cookie attributes alone do not define the schedule",
			cookies: []*http.Cookie{
				{Name: "temporary", MaxAge: 30, Expires: time.Now().Add(time.Minute)},
				{Name: "nexp", Value: "", MaxAge: 4 * 3600, Expires: time.Now().Add(4 * time.Hour)},
			},
			want: wpsDefaultRenewalDelay,
		},
		{
			name: "overflowing ttl falls back",
			cookies: []*http.Cookie{
				{Name: "nexp", Value: "18446744073709551615"},
			},
			want: wpsDefaultRenewalDelay,
		},
		{
			name: "no cookies",
			want: wpsDefaultRenewalDelay,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renewalDelay(tt.cookies); got != tt.want {
				t.Fatalf("renewalDelay() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestNextRenewalRetryDelay(t *testing.T) {
	if got := nextRenewalRetryDelay(0); got != 30*time.Second {
		t.Fatalf("nextRenewalRetryDelay(0) = %s, want 30s", got)
	}
	if got := nextRenewalRetryDelay(30 * time.Second); got != time.Minute {
		t.Fatalf("nextRenewalRetryDelay(30s) = %s, want 1m", got)
	}
	if got := nextRenewalRetryDelay(8 * time.Minute); got != 15*time.Minute {
		t.Fatalf("nextRenewalRetryDelay(8m) = %s, want capped 15m", got)
	}
	if got := nextRenewalRetryDelay(15 * time.Minute); got != 15*time.Minute {
		t.Fatalf("nextRenewalRetryDelay(15m) = %s, want capped 15m", got)
	}
}

func TestRefreshSessionRenewsAndPersistsRotatedCookies(t *testing.T) {
	const initialCookie = "cid=12345; exp=259200; kso_sid=old-kso; nexp=129600; wps_sid=old-wps; csrf=old-csrf"
	saved := 0
	stubWpsStorageSave(t, func(got driver.Driver) {
		saved++
		if got != driver.Driver(nil) && got.GetAddition() == nil {
			t.Error("saved driver has no addition")
		}
	})
	calls := 0
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != "account.wps.cn" || req.URL.Path != "/passport/secure/api/grant_token" {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL)
		}
		if got := req.Header.Get("Cookie"); !strings.Contains(got, "kso_sid=") || !strings.Contains(got, "wps_sid=") {
			t.Errorf("refresh request did not carry the session cookies")
		}
		if got := req.Header.Get("Origin"); got != ENDPOINT_BUSINESS {
			t.Errorf("Origin = %q, want %q", got, ENDPOINT_BUSINESS)
		}
		if got := req.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Errorf("Content-Type = %q, want JSON", got)
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]string
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("invalid refresh request body %q: %v", body, err)
		}
		if len(payload) != 1 || payload["grant_type"] != "refresh_token" {
			t.Errorf("refresh payload = %v, want only grant_type=refresh_token", payload)
		}
		if calls == 1 {
			return withSetCookies(jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","data":{}}`),
				"exp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
				"nexp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
			), nil
		}
		// A later grant may rotate the session identifiers as well as their
		// renewal metadata. All of those Set-Cookie values must be kept.
		return withSetCookies(jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","data":{}}`),
			"exp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
			"kso_sid=rotated-kso; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
			"nexp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
			"wps_sid=rotated-wps; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
		), nil
	})

	d := newBusinessTestClient(t, transport)
	d.login.CompanyID = 619603640
	d.Cookie = initialCookie
	ctx := context.Background()

	delay, err := d.refreshSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if delay != 18*time.Hour {
		t.Fatalf("first renewal delay = %s, want native TTL 18h", delay)
	}
	wantFirst := "cid=12345;exp=64800;kso_sid=old-kso;nexp=64800;wps_sid=old-wps;csrf=old-csrf"
	if d.cookieHeader() != wantFirst {
		t.Fatalf("cookie after first renewal = %q, want %q", d.cookieHeader(), wantFirst)
	}
	if saved != 1 {
		t.Fatalf("storage saves after first renewal = %d, want 1", saved)
	}

	if _, err := d.refreshSession(ctx); err != nil {
		t.Fatal(err)
	}
	wantSecond := "cid=12345;exp=64800;kso_sid=rotated-kso;nexp=64800;wps_sid=rotated-wps;csrf=old-csrf"
	if d.cookieHeader() != wantSecond {
		t.Fatalf("cookie after rotated renewal = %q, want %q", d.cookieHeader(), wantSecond)
	}
	if saved != 2 {
		t.Fatalf("storage saves after rotated renewal = %d, want 2", saved)
	}
	if calls != 2 {
		t.Fatalf("grant_token calls = %d, want 2", calls)
	}
}

func TestRefreshSessionSkipsSaveWhenCookieUnchanged(t *testing.T) {
	saved := 0
	stubWpsStorageSave(t, func(driver.Driver) { saved++ })
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return withSetCookies(jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","data":{}}`),
			"exp=64800; Path=/; Max-Age=64800; Secure",
			"nexp=64800; Path=/; Max-Age=64800; Secure",
		), nil
	})
	d := newBusinessTestClient(t, transport)
	d.Cookie = "cid=12345; exp=64800; nexp=64800"
	delay, err := d.refreshSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if delay != 18*time.Hour {
		t.Fatalf("renewal delay = %s, want native TTL 18h", delay)
	}
	if saved != 0 {
		t.Fatalf("storage saves = %d, want 0 for unchanged cookies", saved)
	}
	if d.cookieHeader() != "cid=12345; exp=64800; nexp=64800" {
		t.Fatalf("cookie changed unexpectedly: %q", d.cookieHeader())
	}
}

func TestRefreshSessionUsesPersonalAccountEndpoint(t *testing.T) {
	saved := 0
	stubWpsStorageSave(t, func(driver.Driver) { saved++ })
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "account.wps.cn" || req.URL.Path != "/passport/secure/api/grant_token" {
			t.Errorf("unexpected personal refresh URL: %s", req.URL)
		}
		if got := req.Header.Get("Origin"); got != ENDPOINT_PERSONAL {
			t.Errorf("Origin = %q, want %q", got, ENDPOINT_PERSONAL)
		}
		return withSetCookies(jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","data":{}}`),
			"exp=64800; Path=/; Domain=wps.cn; Max-Age=64800; Secure",
			"nexp=64800; Path=/; Domain=wps.cn; Max-Age=64800; Secure",
		), nil
	})
	d := &Wps{
		Addition: Addition{Cookie: "wps_sid=old; exp=259200; nexp=129600", Mode: "Personal"},
		login:    &loginState{IsCompanyAccount: false},
		client:   resty.New().SetTransport(transport),
	}
	delay, err := d.refreshSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if delay != 18*time.Hour || saved != 1 {
		t.Fatalf("delay=%s saved=%d, want 18h and 1 save", delay, saved)
	}
	if got := d.cookieHeader(); got != "wps_sid=old;exp=64800;nexp=64800" {
		t.Fatalf("cookie after personal renewal = %q", got)
	}
}

func TestIsPersonalFallsBackToModeBeforeLoginIsLoaded(t *testing.T) {
	d := &Wps{Addition: Addition{Mode: "Business"}, login: &loginState{}}
	if d.isPersonal() {
		t.Fatal("empty login state with Business mode was treated as personal")
	}
	if got := d.accountURL(wpsGrantTokenPath); got != wpsAccountWPSBaseURL+wpsGrantTokenPath {
		t.Fatalf("business account URL = %q", got)
	}
	d.Mode = "Personal"
	if !d.isPersonal() {
		t.Fatal("empty login state with Personal mode was treated as business")
	}
	if got := d.accountURL(wpsGrantTokenPath); got != wpsAccountWPSBaseURL+wpsGrantTokenPath {
		t.Fatalf("personal account URL = %q", got)
	}
	d.login = &loginState{IsCompanyAccount: true, CompanyID: 619603640, UserID: 1662033382}
	d.Mode = "Personal"
	if d.isPersonal() || d.accountURL(wpsGrantTokenPath) != wpsAccountWPSBaseURL+wpsGrantTokenPath {
		t.Fatal("loaded company login state was not preferred over mode")
	}
}

func TestRefreshSessionErrorsDoNotOverwriteCookie(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		setCookies []string
		wantError  string
	}{
		{
			name:       "logged out response ignores error cookies",
			status:     http.StatusForbidden,
			body:       `{"result":"userNotLogin","msg":"please login again"}`,
			setCookies: []string{"exp=64800; Path=/; Max-Age=64800", "nexp=64800; Path=/; Max-Age=64800"},
			wantError:  "userNotLogin",
		},
		{
			name:      "success without renewal cookies",
			status:    http.StatusOK,
			body:      `{"result":"ok","data":{}}`,
			wantError: "did not update any cookies",
		},
		{
			name:      "invalid grant",
			status:    http.StatusBadRequest,
			body:      `{"result":"InvalidArgument","msg":"invalid grant type argument"}`,
			wantError: "invalid grant type argument",
		},
		{
			name:       "success status without ok result ignores cookies",
			status:     http.StatusOK,
			body:       `{"data":{}}`,
			setCookies: []string{"exp=64800; Path=/; Max-Age=64800", "nexp=64800; Path=/; Max-Age=64800"},
			wantError:  `unexpected result ""`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saved := 0
			stubWpsStorageSave(t, func(driver.Driver) { saved++ })
			transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return withSetCookies(jsonHTTPResponse(req, tt.status, tt.body), tt.setCookies...), nil
			})
			d := newBusinessTestClient(t, transport)
			const original = "cid=12345; exp=259200; wps_sid=old; nexp=129600"
			d.Cookie = original
			delay, err := d.refreshSession(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("refreshSession() error = %v, want substring %q", err, tt.wantError)
			}
			if delay != 0 {
				t.Fatalf("delay = %s, want 0 on error", delay)
			}
			if saved != 0 {
				t.Fatalf("storage saves = %d, want 0 on error", saved)
			}
			if d.cookieHeader() != original {
				t.Fatalf("cookie changed on error: %q", d.cookieHeader())
			}
		})
	}
}

func TestRefreshSessionHonorsRequestTimeout(t *testing.T) {
	stubWpsStorageSave(t, func(driver.Driver) { t.Error("timed out refresh must not persist cookies") })
	previousTimeout := wpsRenewalRequestTimeout
	wpsRenewalRequestTimeout = 30 * time.Millisecond
	t.Cleanup(func() { wpsRenewalRequestTimeout = previousTimeout })
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	d := newBusinessTestClient(t, transport)
	const original = "cid=12345; exp=259200; wps_sid=old; nexp=129600"
	d.Cookie = original
	started := time.Now()
	delay, err := d.refreshSession(context.Background())
	if err == nil {
		t.Fatal("refreshSession() succeeded despite request timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("refreshSession() error = %v, want context deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("refresh timeout took %s, want near 30ms", elapsed)
	}
	if delay != 0 || d.cookieHeader() != original {
		t.Fatalf("state changed after timeout: delay=%s cookie=%q", delay, d.cookieHeader())
	}
}

func TestInitRenewsSessionAndStartsScheduler(t *testing.T) {
	const initialCookie = "cid=619603640; exp=259200; kso_sid=old-kso; nexp=129600; wps_sid=old-wps"
	var loginCalls, grantCalls, saves atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v3/islogin":
			loginCalls.Add(1)
			if got := req.Header.Get("Cookie"); !strings.Contains(got, "wps_sid=") {
				t.Errorf("islogin did not receive cookie header")
			}
			return jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","account_num":1,"companyid":619603640,"current_companyid":619603640,"is_company_account":true,"is_plus":true,"userid":1662033382}`), nil
		case "/passport/secure/api/grant_token":
			grantCalls.Add(1)
			return withSetCookies(jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","data":{}}`),
				"exp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
				"nexp=64800; Path=/; Domain=kdocs.cn; Max-Age=64800; Secure",
			), nil
		default:
			t.Fatalf("unexpected request: %s", req.URL)
			return nil, nil
		}
	})
	stubWpsRestyClient(t, transport)
	stubWpsStorageSave(t, func(got driver.Driver) {
		saves.Add(1)
		if w, ok := got.(*Wps); !ok || !strings.Contains(w.Cookie, "exp=64800") {
			t.Errorf("persisted driver does not carry renewed cookies")
		}
	})

	d := &Wps{Addition: Addition{Cookie: initialCookie, Mode: "Business"}}
	if err := d.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	if d.login == nil || d.login.CompanyID != 619603640 || !d.login.IsCompanyAccount {
		t.Fatalf("login state not loaded: %+v", d.login)
	}
	if loginCalls.Load() != 1 || grantCalls.Load() != 1 || saves.Load() != 1 {
		t.Fatalf("calls login=%d grant=%d saves=%d, want 1/1/1", loginCalls.Load(), grantCalls.Load(), saves.Load())
	}
	if got := d.cookieHeader(); got != "cid=619603640;exp=64800;kso_sid=old-kso;nexp=64800;wps_sid=old-wps" {
		t.Fatalf("cookie after Init = %q", got)
	}
	d.renewMu.Lock()
	started := d.renewCancel != nil && d.renewDone != nil
	d.renewMu.Unlock()
	if !started {
		t.Fatal("renewal scheduler was not started")
	}
	if err := d.Drop(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.renewMu.Lock()
	stopped := d.renewCancel == nil && d.renewDone == nil
	d.renewMu.Unlock()
	if !stopped || d.client != nil || d.login != nil {
		t.Fatal("Drop did not stop renewal and clear client state")
	}
}

func TestInitRenewsBeforeRetryingExpiredLoginCheck(t *testing.T) {
	var loginCalls, grantCalls atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v3/islogin":
			if req.URL.Host != "account.kdocs.cn" {
				t.Errorf("islogin host = %q", req.URL.Host)
			}
			if loginCalls.Add(1) == 1 {
				return jsonHTTPResponse(req, http.StatusUnauthorized, `{"result":"userNotLogin","msg":"session expired"}`), nil
			}
			return jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","companyid":619603640,"is_company_account":true,"userid":42}`), nil
		case "/passport/secure/api/grant_token":
			if req.URL.Host != "account.wps.cn" {
				t.Errorf("grant_token host before login state is known = %q, want native account.wps.cn", req.URL.Host)
			}
			grantCalls.Add(1)
			return withSetCookies(jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","data":{}}`),
				"exp=64800; Path=/; Max-Age=64800",
				"nexp=64800; Path=/; Max-Age=64800",
			), nil
		default:
			t.Fatalf("unexpected request: %s", req.URL)
			return nil, nil
		}
	})
	stubWpsRestyClient(t, transport)
	saves := 0
	stubWpsStorageSave(t, func(driver.Driver) { saves++ })

	d := &Wps{Addition: Addition{Cookie: "cid=619603640; exp=0; nexp=0; wps_sid=expired-metadata", Mode: "Business"}}
	if err := d.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	if loginCalls.Load() != 2 || grantCalls.Load() != 1 || saves != 1 {
		t.Fatalf("calls login=%d grant=%d saves=%d, want 2/1/1", loginCalls.Load(), grantCalls.Load(), saves)
	}
	if d.login == nil || d.login.UserID != 42 {
		t.Fatalf("login state not refreshed: %+v", d.login)
	}
}

func TestInitKeepsWorkingCookieWhenRenewalFailsTransiently(t *testing.T) {
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v3/islogin":
			return jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","companyid":619603640,"is_company_account":true,"userid":42}`), nil
		case "/passport/secure/api/grant_token":
			return jsonHTTPResponse(req, http.StatusServiceUnavailable, `{"result":"serviceUnavailable","msg":"try again later"}`), nil
		default:
			t.Fatalf("unexpected request: %s", req.URL)
			return nil, nil
		}
	})
	stubWpsRestyClient(t, transport)
	stubWpsStorageSave(t, func(driver.Driver) { t.Error("failed renewal should not persist cookies") })

	d := &Wps{Addition: Addition{Cookie: "wps_sid=still-valid", Mode: "Business"}}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init() = %v, want best-effort success with still-valid cookie", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	d.renewMu.Lock()
	started := d.renewCancel != nil
	d.renewMu.Unlock()
	if !started {
		t.Fatal("retry scheduler was not started after renewal failure")
	}
	if d.cookieHeader() != "wps_sid=still-valid" {
		t.Fatalf("cookie changed after failed renewal: %q", d.cookieHeader())
	}
}

func TestInitReportsBothLoginAndRenewalFailure(t *testing.T) {
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/v3/islogin" {
			return jsonHTTPResponse(req, http.StatusUnauthorized, `{"result":"userNotLogin","msg":"expired"}`), nil
		}
		return jsonHTTPResponse(req, http.StatusForbidden, `{"result":"userNotLogin","msg":"refresh token expired"}`), nil
	})
	stubWpsRestyClient(t, transport)
	d := &Wps{Addition: Addition{Cookie: "wps_sid=expired", Mode: "Business"}}
	err := d.Init(context.Background())
	if err == nil {
		t.Fatal("Init() succeeded with expired and unrenewable cookie")
	}
	if !strings.Contains(err.Error(), "failed to check login status") || !strings.Contains(err.Error(), "failed to renew session") {
		t.Fatalf("Init() error = %q, want login and renewal context", err)
	}
	d.renewMu.Lock()
	started := d.renewCancel != nil
	d.renewMu.Unlock()
	if started {
		t.Fatal("scheduler started after Init failed")
	}
}

func TestInitRequiresOKResultFromLoginCheck(t *testing.T) {
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/v3/islogin" {
			// HTTP 200 without a machine-readable ok result is not a valid login state.
			return jsonHTTPResponse(req, http.StatusOK, `{"data":{"userid":1}}`), nil
		}
		return jsonHTTPResponse(req, http.StatusForbidden, `{"result":"userNotLogin","msg":"expired"}`), nil
	})
	stubWpsRestyClient(t, transport)
	d := &Wps{Addition: Addition{Cookie: "wps_sid=unknown", Mode: "Business"}}
	err := d.Init(context.Background())
	if err == nil {
		t.Fatal("Init() accepted HTTP 200 without result=ok")
	}
	if !strings.Contains(err.Error(), "failed to check login status") {
		t.Fatalf("Init() error = %q", err)
	}
}

func TestRenewalLoopRepeatsUntilStopped(t *testing.T) {
	var saves atomic.Int32
	stubWpsStorageSave(t, func(driver.Driver) { saves.Add(1) })
	previousMinimum := wpsMinimumRenewalDelay
	wpsMinimumRenewalDelay = 100 * time.Millisecond
	t.Cleanup(func() { wpsMinimumRenewalDelay = previousMinimum })
	granted := make(chan struct{}, 8)
	var calls atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/passport/secure/api/grant_token" {
			t.Errorf("unexpected request: %s", req.URL)
		}
		calls.Add(1)
		granted <- struct{}{}
		// nexp=1 is a one second TTL; the shortened test minimum below lets
		// the loop run with a one second schedule instead of thirty seconds.
		return withSetCookies(jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","data":{}}`),
			"exp=1; Path=/; Max-Age=1",
			"nexp=1; Path=/; Max-Age=1",
		), nil
	})
	d := newBusinessTestClient(t, transport)
	d.Cookie = "wps_sid=keep-alive; exp=259200; nexp=129600"
	d.startRenewal(20 * time.Millisecond)
	defer d.stopRenewal()

	for i := 0; i < 2; i++ {
		select {
		case <-granted:
		case <-time.After(4 * time.Second):
			t.Fatalf("timed out waiting for renewal #%d", i+1)
		}
	}
	d.stopRenewal()
	afterStop := calls.Load()
	if afterStop < 2 {
		t.Fatalf("grant_token calls = %d, want at least 2", afterStop)
	}
	if saves.Load() != 1 {
		t.Fatalf("storage saves = %d, want 1 because exp/nexp values were already renewed", saves.Load())
	}
	time.Sleep(600 * time.Millisecond)
	if got := calls.Load(); got != afterStop {
		t.Fatalf("renewal calls after stop = %d, want %d", got, afterStop)
	}
}
