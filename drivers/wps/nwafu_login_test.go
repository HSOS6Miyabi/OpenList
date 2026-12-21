package wps

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/pkg/cookie"
	"github.com/go-resty/resty/v2"
)

func TestNWAFUTOTPRFC6238(t *testing.T) {
	// RFC 6238 Appendix B SHA-1 test vectors; the AC-1 secret is the ASCII
	// string "12345678901234567890" (base32 encoded below).
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	tests := []struct {
		unix int64
		want string // last six digits of the RFC 8-digit vector
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, tt := range tests {
		got, err := nwafuTOTPCodeAt(secret, time.Unix(tt.unix, 0), 0)
		if err != nil {
			t.Fatalf("nwafuTOTPCodeAt(%d): %v", tt.unix, err)
		}
		if got != tt.want {
			t.Errorf("TOTP at %d = %s, want %s", tt.unix, got, tt.want)
		}
	}

	// RFC 4226 HOTP counter 0 for the same key, reached with a -1 offset.
	got, err := nwafuTOTPCodeAt(secret, time.Unix(59, 0), -1)
	if err != nil || got != "755224" {
		t.Errorf("TOTP offset -1 at T=59 = (%s, %v), want 755224", got, err)
	}

	// Secrets are normalized: lower case, spaces and missing padding are fine.
	got, err = nwafuTOTPCodeAt("gezd gnbv gy3t qojq gezd gnbv gy3t qojq", time.Unix(59, 0), 0)
	if err != nil || got != "287082" {
		t.Errorf("normalized TOTP = (%s, %v), want 287082", got, err)
	}
	got, err = nwafuTOTPCodeAt("JBSWY3DPEHPK3PXP", time.Unix(59, 0), 0)
	if err != nil || len(got) != 6 {
		t.Errorf("unpadded TOTP = (%s, %v), want 6 digits", got, err)
	}

	if _, err := nwafuTOTPCodeAt("not-base32!!", time.Unix(59, 0), 0); err == nil {
		t.Error("invalid base32 secret was accepted")
	}
	if _, err := nwafuTOTPCodeAt("", time.Unix(59, 0), 0); err == nil {
		t.Error("empty secret was accepted")
	}
	if _, err := nwafuTOTPCodeAt(secret, time.Unix(0, 0), -1); err == nil {
		t.Error("negative counter was accepted")
	}
}

func TestNWAFUNextTOTPCodeWaitsForFreshWindow(t *testing.T) {
	previousNow, previousWindow, previousPeriod := nwafuNow, nwafuTOTPFreshWindow, nwafuTOTPPeriod
	nwafuResetTOTPUsage()
	t.Cleanup(func() {
		nwafuNow, nwafuTOTPFreshWindow, nwafuTOTPPeriod = previousNow, previousWindow, previousPeriod
		nwafuResetTOTPUsage()
	})
	previousPeriod = nwafuTOTPPeriod
	nwafuTOTPPeriod = 30
	nwafuTOTPFreshWindow = 1500 * time.Millisecond
	// 1700000039 is 29s into its 30s window: remaining is 1s, less than the
	// 1.5s guard, so the helper must wait (~1.5s) and use the next window.
	start := time.Unix(1700000039, 800_000_000)
	realStart := time.Now()
	nwafuNow = func() time.Time { return start.Add(time.Since(realStart)) }
	got, err := nwafuNextTOTPCode(context.Background(), nwafuMockTOTP)
	if err != nil {
		t.Fatal(err)
	}
	want, err := nwafuTOTPCodeAt(nwafuMockTOTP, time.Unix(1700000040, 0), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("TOTP after window wait = %s, want next-window code %s", got, want)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	// Unix() truncates to whole seconds, so the remaining time is 1s here;
	// raise the guard so the cancelled wait path is exercised.
	nwafuTOTPFreshWindow = 1500 * time.Millisecond
	nwafuNow = func() time.Time { return time.Unix(1700000039, 900_000_000) }
	if _, err := nwafuNextTOTPCode(cancelled, nwafuMockTOTP); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait error = %v, want context.Canceled", err)
	}
}

func TestNWAFUTOTPSingleUseWindowTracking(t *testing.T) {
	previousNow, previousWindow, previousPeriod, previousWait := nwafuNow, nwafuTOTPFreshWindow, nwafuTOTPPeriod, nwafuWaitNextTOTPWindow
	nwafuResetTOTPUsage()
	t.Cleanup(func() {
		nwafuNow, nwafuTOTPFreshWindow, nwafuTOTPPeriod, nwafuWaitNextTOTPWindow = previousNow, previousWindow, previousPeriod, previousWait
		nwafuResetTOTPUsage()
	})
	nwafuTOTPPeriod = 30
	nwafuTOTPFreshWindow = 0
	now := time.Unix(1700000010, 0)
	nwafuNow = func() time.Time { return now }
	waited := 0
	nwafuWaitNextTOTPWindow = func(context.Context) error {
		waited++
		now = now.Add(30 * time.Second)
		return nil
	}
	ctx := context.Background()
	first, err := nwafuNextTOTPCode(ctx, nwafuMockTOTP)
	if err != nil {
		t.Fatal(err)
	}
	// Before a successful submit the same window may be attempted again
	// (e.g. a network retry before reAuthSubmit).
	again, err := nwafuNextTOTPCode(ctx, nwafuMockTOTP)
	if err != nil || again != first || waited != 0 {
		t.Fatalf("unused window: code=%s err=%v waited=%d, want first code without wait", again, err, waited)
	}
	// Once a window's code was accepted it is single use; the next login must
	// wait for (and use) the following window.
	nwafuMarkTOTPWindowUsed(nwafuTOTPWindowFor(now))
	next, err := nwafuNextTOTPCode(ctx, nwafuMockTOTP)
	if err != nil {
		t.Fatal(err)
	}
	if waited != 1 {
		t.Fatalf("used window did not wait for the next window (waited=%d)", waited)
	}
	want, _ := nwafuTOTPCodeAt(nwafuMockTOTP, now, 0)
	if next != want || next == first {
		t.Fatalf("code after used window = %s, want fresh-window code %s", next, want)
	}
}

func TestNWAFUEncryptPassword(t *testing.T) {
	previousReader := nwafuRandReader
	t.Cleanup(func() { nwafuRandReader = previousReader })
	raw := make([]byte, 16+64)
	for i := range raw {
		raw[i] = byte(i * 7)
	}
	nwafuRandReader = bytes.NewReader(raw)
	const password = "p@ss<word>&"
	const salt = "0123456789abcdef"
	encrypted, err := nwafuEncryptPassword(password, salt)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		t.Fatalf("ciphertext is not base64: %v", err)
	}
	if len(ciphertext)%aes.BlockSize != 0 {
		t.Fatalf("ciphertext length %d is not block aligned", len(ciphertext))
	}
	expectedIV := make([]byte, 16)
	expectedPrefix := make([]byte, 64)
	for i := 0; i < 16; i++ {
		expectedIV[i] = nwafuEncryptCharset[int(raw[i])%len(nwafuEncryptCharset)]
	}
	for i := 0; i < 64; i++ {
		expectedPrefix[i] = nwafuEncryptCharset[int(raw[16+i])%len(nwafuEncryptCharset)]
	}
	block, err := aes.NewCipher([]byte(salt))
	if err != nil {
		t.Fatal(err)
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, expectedIV).CryptBlocks(plain, ciphertext)
	pad := int(plain[len(plain)-1])
	if pad <= 0 || pad > aes.BlockSize {
		t.Fatalf("bad PKCS#7 padding %d", pad)
	}
	plain = plain[:len(plain)-pad]
	if string(plain) != string(expectedPrefix)+password {
		t.Fatalf("decrypted plaintext = %q, want random 64-char prefix + password", plain)
	}
	if len(expectedIV)+len(expectedPrefix) != len(raw) {
		t.Fatal("random reader was not fully consumed")
	}

	// Two encryptions with fresh randomness must differ.
	nwafuRandReader = bytes.NewReader(make([]byte, 80))
	again, err := nwafuEncryptPassword(password, salt)
	if err != nil {
		t.Fatal(err)
	}
	if again == encrypted {
		t.Error("two password encryptions produced identical ciphertext")
	}

	if _, err := nwafuEncryptPassword(password, "short"); err == nil {
		t.Error("short pwdEncryptSalt was accepted")
	}
}

func TestNWAFUExtractFormInputs(t *testing.T) {
	inputs := nwafuExtractFormInputs(nwafuMockCASLoginHTML, "pwdFromId")
	if inputs == nil {
		t.Fatal("pwdFromId form not parsed")
	}
	want := map[string]string{
		"_eventId":       "submit",
		"cllt":           "userNameLogin",
		"dllt":           "generalLogin",
		"lt":             "LT-mock-token",
		"pwdEncryptSalt": nwafuMockSalt,
		"execution":      "e1s1",
	}
	for k, v := range want {
		if inputs[k] != v {
			t.Errorf("form input %s = %q, want %q", k, inputs[k], v)
		}
	}
	if got := nwafuExtractFormInputs(`<form id="other"></form>`, "pwdFromId"); got != nil {
		t.Errorf("missing form should return nil, got %v", got)
	}
	// Attribute order and quoting variants must both parse.
	alt := `<form id='pwdFromId'><input value='ex&quot;ec' name=execution><input id="pwdEncryptSalt" value='s2FsdHNhbHRzYWx0c2Fs'/></form>`
	got := nwafuExtractFormInputs(alt, "pwdFromId")
	if got["execution"] != `ex"ec` || got["pwdEncryptSalt"] != "s2FsdHNhbHRzYWx0c2Fs" {
		t.Errorf("alternate attribute quoting parsed as %v", got)
	}
}

func TestNWAFUParseReAuthParams(t *testing.T) {
	page := `<html><script>var reAuthParams = {"isSleepAccount":"0","isMultifactor":true,"reAuthType":8,"service":"https://authserver.nwafu.edu.cn/x?y=1&z=2","reAuthTypeName":"OTP"};</script></html>`
	params, err := nwafuParseReAuthParams(page)
	if err != nil {
		t.Fatal(err)
	}
	if params.IsSleepAccount != "0" || params.IsMultifactor != "true" || params.ReAuthType != "8" ||
		params.Service != "https://authserver.nwafu.edu.cn/x?y=1&z=2" {
		t.Fatalf("parsed params = %+v", params)
	}
	if _, err := nwafuParseReAuthParams(`<html>no params</html>`); err == nil {
		t.Error("missing reAuthParams did not error")
	}
	if _, err := nwafuParseReAuthParams(`var reAuthParams = {bad json};`); err == nil {
		t.Error("invalid reAuthParams JSON did not error")
	}
}

func TestNWAFUDecodeStateLT(t *testing.T) {
	state := base64.StdEncoding.EncodeToString([]byte("lt=applogin&from=abc"))
	if got := nwafuDecodeStateLT(state); got != "applogin" {
		t.Fatalf("nwafuDecodeStateLT = %q, want applogin", got)
	}
	if got := nwafuDecodeStateLT("not-base64!!"); got != "" {
		t.Fatalf("invalid state = %q, want empty", got)
	}
}

func TestNWAFUSelectUser(t *testing.T) {
	company := nwafuLoginUser{UserID: []byte("2"), IsCompanyAccount: true}
	personal := nwafuLoginUser{UserID: []byte("1"), IsCompanyAccount: false}
	def := nwafuLoginUser{UserID: []byte("3"), DefaultSelect: true}

	if u, err := nwafuSelectUser([]nwafuLoginUser{personal}, "Business"); err != nil || string(u.UserID) != "1" {
		t.Fatalf("single user selection = %+v, %v", u, err)
	}
	if u, err := nwafuSelectUser([]nwafuLoginUser{personal, def, company}, "Personal"); err != nil || string(u.UserID) != "3" {
		t.Fatalf("default selected user = %+v, %v", u, err)
	}
	if u, err := nwafuSelectUser([]nwafuLoginUser{personal, company}, "Personal"); err != nil || string(u.UserID) != "1" {
		t.Fatalf("personal preference = %+v, %v", u, err)
	}
	if u, err := nwafuSelectUser([]nwafuLoginUser{personal, company}, "Business"); err != nil || string(u.UserID) != "2" {
		t.Fatalf("business preference = %+v, %v", u, err)
	}
	if _, err := nwafuSelectUser(nil, "Personal"); err == nil {
		t.Error("empty user list did not error")
	}
}

func TestNWAFUCookieJar(t *testing.T) {
	previousNow := nwafuNow
	t.Cleanup(func() { nwafuNow = previousNow })
	nwafuNow = func() time.Time { return time.Unix(nwafuMockNow, 0) }

	jar := newNWAFUCookieJar()
	wpsURL, _ := url.Parse("https://account.wps.cn/api/v3/islogin")
	wpsAPIURL, _ := url.Parse("https://account.wps.cn/api/v5/groups")
	driveURL, _ := url.Parse("https://drive.wps.cn/api/v5/groups")
	kdocsURL, _ := url.Parse("https://account.kdocs.cn/api/v3/islogin")
	authURL, _ := url.Parse("https://authserver.nwafu.edu.cn/authserver/login")

	jar.SetCookies(wpsURL, []*http.Cookie{
		{Name: "wps_sid", Value: "wps-value", Domain: ".wps.cn", Path: "/", Secure: true},
		{Name: "host_only", Value: "host-value", Path: "/", Secure: true},
		{Name: "short", Value: "short-path", Path: "/api/v5", Secure: true},
	})
	jar.SetCookies(kdocsURL, []*http.Cookie{
		{Name: "kdocs_sid", Value: "kdocs-value", Domain: ".kdocs.cn", Path: "/", Secure: true},
	})
	jar.SetCookies(authURL, []*http.Cookie{
		{Name: "CASTGC", Value: "cas-tgt", Path: "/", Secure: true, HttpOnly: true},
		{Name: "route", Value: "cas-route", Path: "/", Secure: true},
	})

	driveNames := map[string]string{}
	for _, c := range jar.Cookies(driveURL) {
		driveNames[c.Name] = c.Value
	}
	if driveNames["wps_sid"] != "wps-value" || len(driveNames) != 1 {
		t.Fatalf("drive.wps.cn cookies = %v, want only the .wps.cn wps_sid", driveNames)
	}

	accountNames := map[string]string{}
	for _, c := range jar.Cookies(wpsURL) {
		accountNames[c.Name] = c.Value
	}
	if accountNames["wps_sid"] != "wps-value" || accountNames["host_only"] != "host-value" {
		t.Fatalf("account.wps.cn cookies = %v", accountNames)
	}
	if _, ok := accountNames["short"]; ok {
		t.Error("path /api/v5 cookie was sent to /api/v3/islogin (path boundary bug)")
	}
	if _, ok := accountNames["kdocs_sid"]; ok {
		t.Error(".kdocs.cn cookie was sent to account.wps.cn")
	}
	apiNames := map[string]string{}
	for _, c := range jar.Cookies(wpsAPIURL) {
		apiNames[c.Name] = c.Value
	}
	if apiNames["short"] != "short-path" {
		t.Errorf("path /api/v5 cookie not sent to /api/v5/groups: %v", apiNames)
	}
	kdocsNames := map[string]string{}
	for _, c := range jar.Cookies(kdocsURL) {
		kdocsNames[c.Name] = c.Value
	}
	if kdocsNames["kdocs_sid"] != "kdocs-value" {
		t.Errorf("kdocs cookies = %v, want .kdocs.cn kdocs_sid", kdocsNames)
	}
	if _, ok := kdocsNames["wps_sid"]; ok {
		t.Error(".wps.cn cookie was sent to account.kdocs.cn")
	}
	// Secure cookies are not sent over plain HTTP.
	httpURL, _ := url.Parse("http://account.wps.cn/")
	if len(jar.Cookies(httpURL)) != 0 {
		t.Error("secure cookies were sent over http")
	}

	capture := jar.captureWPS()
	for _, bad := range []string{"CASTGC", "route"} {
		if _, ok := capture.Values[bad]; ok {
			t.Errorf("CAS cookie %s leaked into the WPS capture", bad)
		}
	}
	for _, want := range []string{"wps_sid", "host_only", "kdocs_sid", "short"} {
		if capture.Values[want] == "" {
			t.Errorf("capture is missing %s: %v", want, capture.Names)
		}
	}

	// Deletion via Max-Age=-1 and expiry via Expires.
	jar.SetCookies(wpsURL, []*http.Cookie{{Name: "host_only", Path: "/", MaxAge: -1}})
	jar.SetCookies(wpsURL, []*http.Cookie{{Name: "wps_sid", Value: "old", Domain: ".wps.cn", Path: "/", Expires: time.Unix(nwafuMockNow-10, 0)}})
	jar.SetCookies(wpsURL, []*http.Cookie{{Name: "gone", Value: "x", Path: "/", Expires: time.Unix(nwafuMockNow-10, 0)}})
	after := map[string]string{}
	for _, c := range jar.Cookies(wpsURL) {
		after[c.Name] = c.Value
	}
	if _, ok := after["host_only"]; ok {
		t.Error("MaxAge=-1 cookie was not deleted")
	}
	if _, ok := after["gone"]; ok {
		t.Error("expired cookie was returned")
	}
	if _, ok := after["wps_sid"]; ok {
		t.Error("expired wps_sid was returned")
	}

	// Deduplicate by name, preferring the broader .wps.cn cookie over a
	// host-only cookie set later in the flow.
	jar2 := newNWAFUCookieJar()
	jar2.SetCookies(wpsURL, []*http.Cookie{
		{Name: "wps_sid", Value: "domain-value", Domain: ".wps.cn", Path: "/", Secure: true},
	})
	jar2.SetCookies(wpsURL, []*http.Cookie{
		{Name: "wps_sid", Value: "host-value", Path: "/", Secure: true},
	})
	cap2 := jar2.captureWPS()
	if cap2.Values["wps_sid"] != "domain-value" {
		t.Fatalf("capture wps_sid = %q, want broader domain value", cap2.Values["wps_sid"])
	}
	if strings.Count(cap2.Header, "wps_sid=") != 1 {
		t.Fatalf("capture header contains duplicate wps_sid: %q", cap2.Header)
	}
}

func TestNWAFURenewalDelayFromCookieHeader(t *testing.T) {
	if got := nwafuRenewalDelayFromCookieHeader("wps_sid=x; exp=259200; nexp=129600"); got != 36*time.Hour {
		t.Errorf("delay = %s, want 36h", got)
	}
	if got := nwafuRenewalDelayFromCookieHeader("wps_sid=x; exp=3600"); got != time.Hour {
		t.Errorf("delay = %s, want 1h", got)
	}
	if got := nwafuRenewalDelayFromCookieHeader("wps_sid=x"); got != wpsDefaultRenewalDelay {
		t.Errorf("delay = %s, want default %s", got, wpsDefaultRenewalDelay)
	}
}

func TestNWAFULoginSuccess(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	mock, _ := nwafuMockTransport(t)
	saved := 0
	var savedCookie string
	stubWpsStorageSave(t, func(got driver.Driver) {
		saved++
		if w, ok := got.(*Wps); ok {
			savedCookie = w.Cookie
		}
	})

	d := &Wps{Addition: nwafuMockCreds()}
	delay, err := d.nwafuLogin(context.Background())
	if err != nil {
		t.Fatalf("nwafuLogin: %v", err)
	}
	if delay != 36*time.Hour {
		t.Fatalf("renewal delay = %s, want 36h from nexp=129600", delay)
	}
	if saved != 1 || savedCookie != d.cookieHeader() {
		t.Fatalf("saved=%d, persisted cookie matches=%v; want one persisted save", saved, savedCookie == d.cookieHeader())
	}

	values := map[string]string{}
	for _, c := range cookie.Parse(d.cookieHeader()) {
		values[c.Name] = c.Value
	}
	want := map[string]string{
		"wps_sid":       nwafuMockWPSID,
		"kso_sid":       nwafuMockKSOSID,
		"rtk":           nwafuMockRTK,
		"rtk_p":         nwafuMockRTKP,
		"itk":           nwafuMockITK,
		"exp":           "259200",
		"nexp":          "129600",
		"sso_only":      "sso-bootstrap",
		"cid":           "619603640",
		"extra_wps":     "wps-value",
		"host_only_wps": "host-only",
	}
	for name, wantValue := range want {
		if values[name] != wantValue {
			t.Errorf("captured cookie %s = %q, want %q", name, values[name], wantValue)
		}
	}
	if len(values["csrf"]) != 32 {
		t.Errorf("captured csrf length = %d, want 32", len(values["csrf"]))
	}
	for _, excluded := range []string{"CASTGC", "route"} {
		if _, ok := values[excluded]; ok {
			t.Errorf("CAS cookie %s leaked into the WPS Cookie header", excluded)
		}
	}

	sequence := make([]string, len(mock.sequence))
	copy(sequence, mock.sequence)
	ordered := []string{
		"GET authserver.nwafu.edu.cn /authserver/login",
		"POST authserver.nwafu.edu.cn /authserver/login",
		"GET authserver.nwafu.edu.cn /authserver/reAuthCheck/reAuthLoginView",
		"POST authserver.nwafu.edu.cn /authserver/reAuthCheck/changeReAuthType.do",
		"POST authserver.nwafu.edu.cn /authserver/reAuthCheck/reAuthSubmit.do",
		"GET authserver.nwafu.edu.cn /authserver/login",
		"GET account.wps.cn /permit/ssoafterlogin.html",
		"POST account.wps.cn /api/v4/oauth/plus/verify_active",
		"GET account.wps.cn /api/v3/login/users",
		"POST account.wps.cn /passport/secure/api/login",
		"GET account.wps.cn /api/v3/islogin",
	}
	next := 0
	for _, got := range sequence {
		if next < len(ordered) && got == ordered[next] {
			next++
		}
	}
	if next != len(ordered) {
		t.Fatalf("request sequence mismatch; matched %d/%d (%s); full sequence: %v", next, len(ordered), ordered[next], sequence)
	}
	if mock.passwordPosts != 1 || mock.totpSubmissions != 1 || mock.passportLogins != 1 {
		t.Fatalf("call counts password=%d totp=%d passport=%d", mock.passwordPosts, mock.totpSubmissions, mock.passportLogins)
	}
	body := mock.lastPassportBody
	if body.SLV != "none" || body.SSID != nwafuMockSSID || body.Page != "applogin" || body.From != "" || body.AppendOnly {
		t.Fatalf("passport login body = %+v", body)
	}
	if raw, _ := json.Marshal(body.UserIDs); string(raw) != "[1662033382]" {
		t.Fatalf("passport user_ids = %s", raw)
	}
	if mock.lastVerifyForm.Get("ticket") != nwafuMockTicket || mock.lastVerifyForm.Get("code") != nwafuMockOAuthCode ||
		mock.lastVerifyForm.Get("csrfmiddlewaretoken") != values["csrf"] || mock.lastCSRF != values["csrf"] {
		t.Fatalf("verify_active form = %v, csrf header=%q", mock.lastVerifyForm, mock.lastCSRF)
	}
}

func TestNWAFULoginRetriesTransientFailure(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) { m.passportFailures = 2 })
	d := &Wps{Addition: nwafuMockCreds()}
	delay, err := d.nwafuLogin(context.Background())
	if err != nil {
		t.Fatalf("nwafuLogin should recover after transient 500s: %v", err)
	}
	if delay != 36*time.Hour {
		t.Fatalf("delay = %s, want 36h", delay)
	}
	if mock.passportLogins != 3 {
		t.Fatalf("passport login attempts = %d, want 3", mock.passportLogins)
	}
	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("cookie was not replaced after recovery: %q", d.cookieHeader())
	}
}

func TestNWAFULoginRetryIsBounded(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) { m.passportFailures = 100 })
	d := &Wps{Addition: nwafuMockCreds()}
	saved := 0
	stubWpsStorageSave(t, func(driver.Driver) { saved++ })
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded despite persistent 500s")
	}
	if !strings.Contains(err.Error(), "after 3 attempt(s)") {
		t.Fatalf("error = %v, want bounded 3 attempts", err)
	}
	if mock.passportLogins != 3 {
		t.Fatalf("passport login attempts = %d, want exactly 3", mock.passportLogins)
	}
	if saved != 0 || d.cookieHeader() != "" {
		t.Fatalf("failed login published state: saved=%d cookie=%q", saved, d.cookieHeader())
	}
}

func TestNWAFULoginWrongPasswordIsNotRetried(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) { m.passwordReject = true })
	d := &Wps{Addition: nwafuMockCreds()}
	_, err := d.nwafuLogin(context.Background())
	if err == nil {
		t.Fatal("nwafuLogin succeeded with rejected credentials")
	}
	if !strings.Contains(err.Error(), "after 1 attempt(s)") || !strings.Contains(err.Error(), "cas-password") ||
		!strings.Contains(err.Error(), "用户名或密码错误") {
		t.Fatalf("error = %v, want non-retryable cas-password failure after 1 attempt", err)
	}
	if mock.passwordPosts != 1 || mock.totpSubmissions != 0 {
		t.Fatalf("password posts=%d totp submissions=%d, want 1/0", mock.passwordPosts, mock.totpSubmissions)
	}
}

func TestNWAFULoginTOTPRetryWithSkewOffsets(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, _ := nwafuMockTransportWith(t, func(m *nwafuMock) { m.totpRejectFirst = 3 })
	d := &Wps{Addition: nwafuMockCreds()}
	if _, err := d.nwafuLogin(context.Background()); err != nil {
		t.Fatalf("nwafuLogin should recover after a rejected TOTP window: %v", err)
	}
	if mock.totpSubmissions != 4 {
		t.Fatalf("TOTP submissions = %d, want 3 rejected skew attempts + 1 success", mock.totpSubmissions)
	}
	if mock.passportLogins != 1 || mock.passwordPosts != 2 {
		t.Fatalf("password=%d passport=%d, want 2/1", mock.passwordPosts, mock.passportLogins)
	}
}

func TestNWAFUCASErrorMessage(t *testing.T) {
	body := []byte(`<html><body><div class="x"><span id="showErrorTip"><span>账号已冻结，冻结原因：账号在多处客户端登录，预计解冻时间：2026-12-22 04:42:18</span></span></div></body></html>`)
	if got := nwafuCASErrorMessage(body); got != "账号已冻结，冻结原因：账号在多处客户端登录，预计解冻时间：2026-12-22 04:42:18" {
		t.Fatalf("nwafuCASErrorMessage = %q", got)
	}
	if got := nwafuCASErrorMessage([]byte(`<html><body>no error element</body></html>`)); got != "" {
		t.Fatalf("missing error element = %q, want empty", got)
	}
}

func TestNWAFUInitCredentialOnly(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	mock, tr := nwafuMockTransport(t)
	stubNWAFURestyClient(t, tr)
	saved := 0
	stubWpsStorageSave(t, func(driver.Driver) { saved++ })

	d := &Wps{Addition: nwafuMockCreds()}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init with NWAFU credentials only: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })

	if d.cookieHeader() == "" || !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("Init did not publish the NWAFU login cookie: %q", d.cookieHeader())
	}
	if d.login == nil || d.login.UserID != 1662033382 || d.login.CompanyID != 619603640 || !d.login.IsCompanyAccount {
		t.Fatalf("login state = %+v", d.login)
	}
	if mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}) != 1 {
		t.Fatalf("passport login count = %d, want 1", mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}))
	}
	if got := mock.count(&http.Request{Method: http.MethodGet, Host: "account.kdocs.cn", URL: mustURL("/api/v3/islogin")}); got != 1 {
		t.Fatalf("kdocs islogin count = %d, want 1", got)
	}
	if got := mock.count(&http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}); got != 1 {
		t.Fatalf("grant_token count = %d, want 1", got)
	}
	if saved < 1 || !strings.Contains(d.cookieHeader(), "exp=64800") {
		t.Fatalf("saved=%d cookie=%q, want persisted renewal rotation", saved, d.cookieHeader())
	}
	d.renewMu.Lock()
	started := d.renewCancel != nil && d.renewDone != nil
	d.renewMu.Unlock()
	if !started {
		t.Fatal("renewal scheduler was not started after credential login")
	}
	if err := d.Drop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNWAFUInitExpiredCookieFallsBackToLogin(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })
	stubNWAFURestyClient(t, tr)
	stubNoopWpsStorageSave(t)

	addition := nwafuMockCreds()
	addition.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d := &Wps{Addition: addition}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init with expired cookie + NWAFU credentials: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })

	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("cookie was not replaced by NWAFU login: %q", d.cookieHeader())
	}
	kdocs := &http.Request{Method: http.MethodGet, Host: "account.kdocs.cn", URL: mustURL("/api/v3/islogin")}
	grant := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}
	passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
	if got := mock.count(kdocs); got != 2 {
		t.Fatalf("kdocs islogin calls = %d, want 2 (failed then ok)", got)
	}
	if mock.count(grant) != 1 || mock.count(passport) != 1 {
		t.Fatalf("grant_token=%d passport=%d, want 1/1", mock.count(grant), mock.count(passport))
	}
	if d.login == nil || d.login.Result != "ok" {
		t.Fatalf("login state not refreshed: %+v", d.login)
	}
}

func TestNWAFUInitValidCookieRefreshFailureFallsBackToLogin(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })
	stubNWAFURestyClient(t, tr)
	stubNoopWpsStorageSave(t)

	addition := nwafuMockCreds()
	addition.Cookie = "wps_sid=" + nwafuMockWPSID + "; exp=259200; nexp=129600"
	d := &Wps{Addition: addition}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
	grant := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}
	if mock.count(passport) != 1 {
		t.Fatalf("passport login count = %d, want 1 after grant_token failure", mock.count(passport))
	}
	if mock.count(grant) != 1 {
		t.Fatalf("grant_token count = %d, want 1", mock.count(grant))
	}
	if !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		t.Fatalf("cookie invalid after fallback: %q", d.cookieHeader())
	}
}

func TestNWAFUInitReportsIncompleteCredentials(t *testing.T) {
	d := &Wps{Addition: Addition{NWAFUUsername: "only-user"}}
	err := d.Init(context.Background())
	if err == nil || !strings.Contains(err.Error(), "nwafu credentials incomplete") {
		t.Fatalf("Init error = %v, want incomplete credentials error", err)
	}
	if d.client != nil {
		t.Fatal("client created despite invalid configuration")
	}
}

func TestNWAFUAutoReloginOn401(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, tr := nwafuMockTransport(t)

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
		t.Fatalf("getGroups after automatic NWAFU re-login: %v", err)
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
}

func TestNWAFUCookieOnlyModeDoesNotCallNWAFU(t *testing.T) {
	stubNWAFUClock(t)
	mock, tr := nwafuMockTransport(t)
	stubNWAFURestyClient(t, tr)
	stubNoopWpsStorageSave(t)

	d := &Wps{Addition: Addition{Cookie: "wps_sid=" + nwafuMockWPSID + "; exp=259200; nexp=129600", Mode: "Business"}}
	if err := d.Init(context.Background()); err != nil {
		t.Fatalf("cookie-only Init: %v", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	if err := d.Drop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mock.hasCall("GET account.wps.cn /p/oauth/url") || mock.hasCall("POST account.wps.cn /passport/secure/api/login") {
		t.Fatalf("cookie-only Init unexpectedly started a NWAFU login: %v", mock.sequence)
	}
}

func TestNWAFURenewalLoopReloginsAfterGrantTokenFailure(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) { m.grantFail = true })

	d := &Wps{Addition: nwafuMockCreds(), login: &loginState{}}
	d.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d.client = resty.New().SetTransport(tr)
	d.startRenewal(10 * time.Millisecond)
	defer d.stopRenewal()

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(d.cookieHeader(), "wps_sid="+nwafuMockWPSID) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for renewal-loop NWAFU re-login; calls=%v", mock.sequence)
		}
		time.Sleep(5 * time.Millisecond)
	}
	grant := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}
	passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
	if mock.count(grant) != 1 || mock.count(passport) != 1 {
		t.Fatalf("grant_token=%d passport=%d, want 1/1", mock.count(grant), mock.count(passport))
	}
	stopped := make(chan struct{})
	go func() {
		d.stopRenewal()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stopRenewal did not return after automatic re-login")
	}
	before := mock.totalCalls()
	time.Sleep(80 * time.Millisecond)
	if after := mock.totalCalls(); after != before {
		t.Fatalf("renewal loop kept running after stop: calls %d -> %d", before, after)
	}
}

func TestNWAFURenewalLoopBacksOffWhenLoginFails(t *testing.T) {
	stubNWAFUClock(t)
	stubNWAFUTestTimings(t)
	stubNoopWpsStorageSave(t)
	mock, tr := nwafuMockTransportWith(t, func(m *nwafuMock) {
		m.grantFail = true
		m.passportFailures = 100
	})

	d := &Wps{Addition: nwafuMockCreds(), login: &loginState{}}
	d.Cookie = "wps_sid=expired; exp=0; nexp=0"
	d.client = resty.New().SetTransport(tr)
	d.startRenewal(10 * time.Millisecond)
	defer d.stopRenewal()

	passport := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/login")}
	grant := &http.Request{Method: http.MethodPost, Host: "account.wps.cn", URL: mustURL("/passport/secure/api/grant_token")}
	deadline := time.Now().Add(3 * time.Second)
	for mock.count(passport) < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for bounded login attempts; passport=%d", mock.count(passport))
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got := mock.count(passport); got != 3 {
		t.Fatalf("passport attempts = %d, want exactly 3 (bounded, then backoff)", got)
	}
	if got := mock.count(grant); got != 1 {
		t.Fatalf("grant_token calls = %d, want 1 while backed off", got)
	}
	stopped := make(chan struct{})
	go func() {
		d.stopRenewal()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stopRenewal hung after failed NWAFU re-login")
	}
}

func mustURL(path string) *url.URL {
	u, _ := url.Parse("https://mock" + path)
	return u
}
