package wps

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/go-resty/resty/v2"
)

// Mock protocol constants for the pure-HTTP NWAFU login tests.
const (
	nwafuMockUsername  = "mock-student"
	nwafuMockPassword  = "mock-password"
	nwafuMockTOTP      = "JBSWY3DPEHPK3PXP"
	nwafuMockSalt      = "0123456789abcdef"
	nwafuMockSSID      = "MOCK-SSID-123"
	nwafuMockWPSID     = "mock-wps-sid"
	nwafuMockKSOSID    = "mock-kso-sid"
	nwafuMockRTK       = "mock-rtk"
	nwafuMockRTKP      = "mock-rtk-p"
	nwafuMockITK       = "mock-itk"
	nwafuMockService   = "https://account.wps.cn/permit/ssoafterlogin.html?cb=mock"
	nwafuMockNow       = int64(1700000010) // %30 == 0 -> a fresh TOTP window (30s left)
	nwafuMockOAuthCode = "mock-oauth-code"
	nwafuMockTicket    = "ST-mock-ticket"
)

// nwafuMock is a fake account.wps.cn + authserver.nwafu.edu.cn + account.kdocs.cn.
// All three production hostnames are routed to the same httptest TLS server by
// nwafuMockTransport, so the login code keeps using its real URLs and real
// cookie domains (.wps.cn / authserver.nwafu.edu.cn).
type nwafuMock struct {
	t        *testing.T
	mu       sync.Mutex
	calls    map[string]int
	sequence []string

	// Configurable behavior.
	passwordReject   bool
	totpRejectFirst  int
	grantFail        bool
	passportFailures int
	users            []nwafuLoginUser

	// Observed state.
	passwordPosts    int
	totpSubmissions  int
	totpSuccess      bool
	casSeq           int
	casSessions      map[string]string
	passportLogins   int
	lastPassportBody nwafuPassportLoginRequest
	lastVerifyForm   url.Values
	lastCSRF         string
	groupsCalls      int
}

func newNWAFUMock(t *testing.T) *nwafuMock {
	return &nwafuMock{t: t, calls: make(map[string]int)}
}

func (m *nwafuMock) record(r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	key := r.Method + " " + host + " " + r.URL.Path
	m.mu.Lock()
	m.calls[key]++
	m.sequence = append(m.sequence, key)
	m.mu.Unlock()
}

func (m *nwafuMock) count(r *http.Request) int {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[r.Method+" "+host+" "+r.URL.Path]
}

func (m *nwafuMock) totalCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sequence)
}

func (m *nwafuMock) hasCall(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[key] > 0
}

func (m *nwafuMock) validSession(r *http.Request) bool {
	c, err := r.Cookie("wps_sid")
	return err == nil && c.Value == nwafuMockWPSID
}

func mockWriteJSON(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func mockAddCookies(w http.ResponseWriter, cookies ...string) {
	for _, c := range cookies {
		w.Header().Add("Set-Cookie", c)
	}
}

func nwafuMockDecryptPassword(t *testing.T, encrypted, salt string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		t.Fatalf("mock: decode encrypted password: %v", err)
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		t.Fatalf("mock: encrypted password length %d is not a multiple of the AES block size", len(raw))
	}
	block, err := aes.NewCipher([]byte(salt))
	if err != nil {
		t.Fatalf("mock: aes key: %v", err)
	}
	// The real CAS server does not receive the random IV; because the first
	// 64 plaintext bytes are a random blind, decrypting with a zero IV only
	// garbles that blind and the password after byte 64 is intact.
	out := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(out, raw)
	pad := int(out[len(out)-1])
	if pad <= 0 || pad > aes.BlockSize || pad > len(out) {
		t.Fatalf("mock: invalid PKCS#7 padding %d", pad)
	}
	plain := out[:len(out)-pad]
	if len(plain) < 64 {
		t.Fatalf("mock: plaintext too short (%d bytes)", len(plain))
	}
	return string(plain[64:])
}

func (m *nwafuMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.record(r)
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	path := r.URL.Path

	switch {
	case host == "account.wps.cn" && path == "/" && r.Method == http.MethodGet:
		mockAddCookies(w, "_ku=bootstrap-ku; Path=/; Domain=.wps.cn; Secure")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body>WPS account home</body></html>")

	case host == "account.wps.cn" && path == "/p/oauth/url" && r.Method == http.MethodGet:
		q := r.URL.Query()
		if q.Get("action") != "verify" || q.Get("utype") != "plus" || q.Get("lt") != "applogin" ||
			q.Get("keeponline") != "1" || q.Get("company_code") != "nwafu" ||
			q.Get("cb") != "https://account.wps.cn/v1/verifycallbackapp?lt=applogin&cb=" {
			mockWriteJSON(w, http.StatusBadRequest, map[string]string{"result": "InvalidArgument", "msg": "unexpected oauth params"})
			return
		}
		loginURL := "https://authserver.nwafu.edu.cn/authserver/login?service=" + url.QueryEscape(nwafuMockService)
		mockWriteJSON(w, http.StatusOK, map[string]string{"result": "ok", "url": loginURL})

	case host == "authserver.nwafu.edu.cn" && path == "/authserver/login" && r.Method == http.MethodGet:
		m.mu.Lock()
		done := false
		if c, err := r.Cookie("CASTGC"); err == nil {
			done = m.casSessions[c.Value] == "done"
		}
		m.mu.Unlock()
		if done {
			state := base64.StdEncoding.EncodeToString([]byte("lt=applogin&x=mock"))
			callback := "https://account.wps.cn/permit/ssoafterlogin.html?ticket=" + nwafuMockTicket +
				"&code=" + nwafuMockOAuthCode +
				"&state=" + url.QueryEscape(state) +
				"&from=&logintype=applogin&cb="
			http.Redirect(w, r, callback, http.StatusFound)
			return
		}
		m.mu.Lock()
		m.casSeq++
		sid := fmt.Sprintf("mock-cas-%d", m.casSeq)
		if m.casSessions == nil {
			m.casSessions = make(map[string]string)
		}
		m.casSessions[sid] = "pending"
		m.mu.Unlock()
		mockAddCookies(w, "CASTGC="+sid+"; Path=/; HttpOnly; Secure", "route=mock-cas-route; Path=/; Secure")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, nwafuMockCASLoginHTML)

	case host == "authserver.nwafu.edu.cn" && path == "/authserver/login" && r.Method == http.MethodPost:
		_ = r.ParseForm()
		m.mu.Lock()
		m.passwordPosts++
		reject := m.passwordReject
		m.mu.Unlock()
		form := r.PostForm
		if reject || form.Get("username") != nwafuMockUsername || form.Get("_eventId") != "submit" ||
			form.Get("cllt") != "userNameLogin" || form.Get("dllt") != "generalLogin" ||
			form.Get("execution") != "e1s1" || form.Get("lt") != "LT-mock-token" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `<html><body><span id="showErrorTip"><span>用户名或密码错误</span></span></body></html>`)
			return
		}
		decrypted := nwafuMockDecryptPassword(m.t, form.Get("password"), nwafuMockSalt)
		if decrypted != nwafuMockPassword {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `<html><body><span id="showErrorTip"><span>用户名或密码错误</span></span></body></html>`)
			return
		}
		reauthURL := "/authserver/reAuthCheck/reAuthLoginView?isMultifactor=true&reAuthType=8&service=" + url.QueryEscape(nwafuMockService)
		w.Header().Set("Location", reauthURL)
		w.WriteHeader(http.StatusFound)

	case host == "authserver.nwafu.edu.cn" && path == "/authserver/reAuthCheck/reAuthLoginView" && r.Method == http.MethodGet:
		params, _ := json.Marshal(map[string]interface{}{
			"isSleepAccount": "0",
			"isMultifactor":  "true",
			"reAuthType":     "8",
			"service":        nwafuMockService,
		})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<html><body><script>var reAuthParams = %s;</script></body></html>", params)

	case host == "authserver.nwafu.edu.cn" && path == "/authserver/reAuthCheck/changeReAuthType.do" && r.Method == http.MethodPost:
		_ = r.ParseForm()
		form := r.PostForm
		if form.Get("reAuthType") != "10" || form.Get("isMultifactor") != "true" ||
			form.Get("service") != nwafuMockService || r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
			!strings.Contains(r.Header.Get("Referer"), "reAuthLoginView") {
			mockWriteJSON(w, http.StatusOK, map[string]interface{}{"code": "0", "message": "bad switch request"})
			return
		}
		mockWriteJSON(w, http.StatusOK, map[string]interface{}{
			"code": "1",
			"data": map[string]interface{}{"reAuthType": "10", "otpIsBind": true},
		})

	case host == "authserver.nwafu.edu.cn" && path == "/authserver/reAuthCheck/reAuthSubmit.do" && r.Method == http.MethodPost:
		_ = r.ParseForm()
		form := r.PostForm
		m.mu.Lock()
		m.totpSubmissions++
		reject := m.totpRejectFirst > 0
		if reject {
			m.totpRejectFirst--
		}
		m.mu.Unlock()
		want, err := nwafuTOTPCodeAt(nwafuMockTOTP, nwafuNow(), 0)
		if err != nil {
			mockWriteJSON(w, http.StatusOK, map[string]interface{}{"code": "reAuth_failed", "msg": err.Error()})
			return
		}
		ok := !reject && form.Get("otpCode") == want && form.Get("reAuthType") == "10" &&
			form.Get("isMultifactor") == "true" && form.Get("service") == nwafuMockService &&
			form.Get("skipTmpReAuth") == "false" && form.Get("password") == "" &&
			form.Get("dynamicCode") == "" && form.Get("uuid") == "" &&
			form.Get("answer1") == "" && form.Get("answer2") == ""
		if !ok {
			mockWriteJSON(w, http.StatusOK, map[string]interface{}{"code": "reAuth_failed", "msg": "认证失败"})
			return
		}
		m.mu.Lock()
		m.totpSuccess = true
		if c, err := r.Cookie("CASTGC"); err == nil && m.casSessions != nil && m.casSessions[c.Value] == "pending" {
			m.casSessions[c.Value] = "done"
		} else {
			for sid, st := range m.casSessions {
				if st == "pending" {
					m.casSessions[sid] = "done"
					break
				}
			}
		}
		m.mu.Unlock()
		mockWriteJSON(w, http.StatusOK, map[string]interface{}{"code": "reAuth_success", "msg": "认证成功"})

	case host == "account.wps.cn" && path == "/permit/ssoafterlogin.html" && r.Method == http.MethodGet:
		mockAddCookies(w, "sso_only=sso-bootstrap; Path=/; Domain=.wps.cn; Secure")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body>sso bootstrap</body></html>")

	case host == "account.wps.cn" && path == "/api/v4/oauth/plus/verify_active" && r.Method == http.MethodPost:
		_ = r.ParseForm()
		form := r.PostForm
		csrfCookie, err := r.Cookie("csrf")
		m.mu.Lock()
		m.lastVerifyForm = form
		m.lastCSRF = r.Header.Get("X-CSRFToken")
		m.mu.Unlock()
		if err != nil || csrfCookie.Value == "" || form.Get("csrfmiddlewaretoken") != csrfCookie.Value ||
			r.Header.Get("X-CSRFToken") != csrfCookie.Value || r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
			form.Get("ticket") != nwafuMockTicket || form.Get("code") != nwafuMockOAuthCode ||
			form.Get("state") == "" || !strings.Contains(r.Header.Get("Referer"), "ssoafterlogin.html") {
			mockWriteJSON(w, http.StatusForbidden, map[string]string{"result": "HaveNotVerify", "msg": "bad verify_active params"})
			return
		}
		mockWriteJSON(w, http.StatusOK, map[string]interface{}{
			"bind_list": nil,
			"cb":        "https://account.wps.cn/v1/verifycallbackapp?lt=applogin&cb=",
			"result":    "ok",
			"ssid":      nwafuMockSSID,
		})

	case host == "account.wps.cn" && path == "/api/v3/login/users" && r.Method == http.MethodGet:
		if r.URL.Query().Get("ssid") != nwafuMockSSID || r.URL.Query().Get("filter_rule") != "normal" ||
			r.URL.Query().Get("check_rule") != "second_phone" || r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			mockWriteJSON(w, http.StatusBadRequest, map[string]string{"result": "InvalidParam", "msg": "bad users query"})
			return
		}
		m.mu.Lock()
		users := m.users
		m.mu.Unlock()
		if len(users) == 0 {
			users = []nwafuLoginUser{{
				UserID:           json.RawMessage("1662033382"),
				Nickname:         "Mock User",
				DefaultSelect:    true,
				IsCompanyAccount: true,
				IsLogin:          true,
				IsCurrent:        true,
				Status:           json.RawMessage("1"),
			}}
		}
		mockWriteJSON(w, http.StatusOK, map[string]interface{}{"result": "ok", "users": users})

	case host == "account.wps.cn" && path == "/passport/secure/api/login" && r.Method == http.MethodPost:
		var payload nwafuPassportLoginRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			mockWriteJSON(w, http.StatusBadRequest, map[string]string{"result": "InvalidParam", "msg": err.Error()})
			return
		}
		m.mu.Lock()
		m.lastPassportBody = payload
		m.passportLogins++
		failures := m.passportFailures
		if failures > 0 {
			m.passportFailures--
		}
		m.mu.Unlock()
		if failures > 0 {
			mockWriteJSON(w, http.StatusInternalServerError, map[string]string{"result": "serviceUnavailable", "msg": "try again later"})
			return
		}
		csrfCookie, err := r.Cookie("csrf")
		userIDs, _ := json.Marshal(payload.UserIDs)
		if err != nil || csrfCookie.Value == "" || r.Header.Get("X-CSRFToken") != csrfCookie.Value ||
			payload.SSID != nwafuMockSSID || payload.SLV != "none" || payload.AppendOnly ||
			payload.Page != "applogin" || payload.From != "" ||
			string(userIDs) != `[1662033382]` ||
			!strings.Contains(r.Header.Get("Referer"), "/v1/chooseaccount") ||
			r.Header.Get("Origin") != "https://account.wps.cn" {
			mockWriteJSON(w, http.StatusForbidden, map[string]string{"result": "InvalidParam", "msg": "bad passport login request"})
			return
		}
		mockAddCookies(w,
			"_ku=mock-ku; Path=/; Domain=.wps.cn; Secure; HttpOnly",
			"cid=619603640; Path=/; Domain=.wps.cn; Secure",
			"coa_id=mock-coa; Path=/; Domain=.wps.cn; Secure",
			"cv=mock-cv; Path=/; Domain=.wps.cn; Secure",
			"exp=259200; Path=/; Domain=.wps.cn; Max-Age=259200; Secure",
			"itk="+nwafuMockITK+"; Path=/; Domain=.wps.cn; Secure",
			"kso_sid="+nwafuMockKSOSID+"; Path=/; Domain=.wps.cn; Secure",
			"nexp=129600; Path=/; Domain=.wps.cn; Max-Age=129600; Secure",
			"uid=1662033382; Path=/; Domain=.wps.cn; Secure",
			"wps_sid="+nwafuMockWPSID+"; Path=/; Domain=.wps.cn; Secure",
			"rtk="+nwafuMockRTK+"; Path=/; Domain=.wps.cn; Secure",
			"rtk_p="+nwafuMockRTKP+"; Path=/; Domain=.wps.cn; Secure",
			"host_only_wps=host-only; Path=/; Secure",
			"extra_wps=wps-value; Path=/; Domain=.wps.cn; Secure",
		)
		mockWriteJSON(w, http.StatusOK, map[string]interface{}{
			"result": "ok",
			"data": map[string]interface{}{
				"callback":           "",
				"is_company_account": true,
				"companyid":          619603640,
				"userid":             1662033382,
				"changepwd":          false,
			},
		})

	case path == "/api/v3/islogin" && r.Method == http.MethodGet:
		if m.validSession(r) {
			mockWriteJSON(w, http.StatusOK, map[string]interface{}{
				"result": "ok", "account_num": 1, "companyid": 619603640,
				"current_companyid": 619603640, "is_company_account": true,
				"is_plus": true, "loginmode": "plus:", "userid": 1662033382,
			})
			return
		}
		mockWriteJSON(w, http.StatusUnauthorized, map[string]string{"result": "userNotLogin", "msg": "session expired"})

	case host == "account.wps.cn" && path == "/passport/secure/api/grant_token" && r.Method == http.MethodPost:
		m.mu.Lock()
		fail := m.grantFail
		m.mu.Unlock()
		if fail {
			mockWriteJSON(w, http.StatusForbidden, map[string]string{"result": "userNotLogin", "msg": "refresh token expired"})
			return
		}
		mockAddCookies(w,
			"exp=64800; Path=/; Domain=.wps.cn; Max-Age=64800; Secure",
			"nexp=64800; Path=/; Domain=.wps.cn; Max-Age=64800; Secure",
		)
		mockWriteJSON(w, http.StatusOK, map[string]interface{}{"result": "ok", "data": map[string]interface{}{}})

	case path == "/api/v3/groups" && r.Method == http.MethodGet:
		// Personal mode drive endpoint on drive.wps.cn.
		m.mu.Lock()
		m.groupsCalls++
		m.mu.Unlock()
		if !m.validSession(r) {
			mockWriteJSON(w, http.StatusUnauthorized, map[string]string{"result": "userNotLogin", "msg": "session expired"})
			return
		}
		mockWriteJSON(w, http.StatusOK, map[string]interface{}{
			"result": "ok",
			"groups": []map[string]interface{}{{"id": 7, "name": "MockPersonal"}},
		})

	default:
		mockWriteJSON(w, http.StatusNotFound, map[string]string{"result": "notFound", "msg": r.Method + " " + r.URL.String()})
	}
}

const nwafuMockCASLoginHTML = `<!DOCTYPE html>
<html><head><title>统一身份认证</title></head><body>
<form method="post" id="pwdFromId" action="/authserver/login">
  <input type="hidden" name="_eventId" value="submit" />
  <input type="hidden" id="cllt" name="cllt" value="userNameLogin" />
  <input type="hidden" id="dllt" name="dllt" value="generalLogin" />
  <input type="hidden" name="lt" id="lt" value="LT-mock-token" />
  <input type="hidden" id="pwdEncryptSalt" value="0123456789abcdef" />
  <input type="hidden" id="execution" name="execution" value="e1s1" />
  <input type="text" name="username" value="" />
  <input type="password" name="password" value="" />
</form>
</body></html>`

// nwafuMockTransport routes every dial to the httptest TLS server while keeping
// the original production hostname in the URL/Host header.
func nwafuMockTransport(t *testing.T) (*nwafuMock, *http.Transport) {
	t.Helper()
	return nwafuMockTransportWith(t, nil)
}

func nwafuMockTransportWith(t *testing.T, configure func(*nwafuMock)) (*nwafuMock, *http.Transport) {
	t.Helper()
	m := newNWAFUMock(t)
	if configure != nil {
		configure(m)
	}
	srv := httptest.NewTLSServer(m)
	t.Cleanup(srv.Close)
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	previous := nwafuLoginHTTPTransport
	nwafuLoginHTTPTransport = tr
	t.Cleanup(func() {
		nwafuLoginHTTPTransport = previous
		tr.CloseIdleConnections()
	})
	return m, tr
}

func stubNWAFUClock(t *testing.T) {
	t.Helper()
	previous := nwafuNow
	nwafuNow = func() time.Time { return time.Unix(nwafuMockNow, 0) }
	nwafuResetTOTPUsage()
	t.Cleanup(func() {
		nwafuNow = previous
		nwafuResetTOTPUsage()
	})
}

func stubNWAFUTestTimings(t *testing.T) {
	t.Helper()
	prevAttempts, prevDelay, prevMax := nwafuLoginMaxAttempts, nwafuLoginRetryDelay, nwafuLoginMaxRetryDelay
	prevOTPSleep := nwafuTOTPRetrySleep
	prevWaitWindow := nwafuWaitNextTOTPWindow
	nwafuLoginMaxAttempts = 3
	nwafuLoginRetryDelay = time.Millisecond
	nwafuLoginMaxRetryDelay = 2 * time.Millisecond
	nwafuTOTPRetrySleep = time.Millisecond
	nwafuWaitNextTOTPWindow = func(ctx context.Context) error {
		return nwafuSleep(ctx, 2*time.Millisecond)
	}
	t.Cleanup(func() {
		nwafuLoginMaxAttempts, nwafuLoginRetryDelay, nwafuLoginMaxRetryDelay = prevAttempts, prevDelay, prevMax
		nwafuTOTPRetrySleep = prevOTPSleep
		nwafuWaitNextTOTPWindow = prevWaitWindow
	})
}

func stubNWAFURestyClient(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	previous := newWpsRestyClient
	newWpsRestyClient = func() *resty.Client {
		return resty.New().SetTransport(transport)
	}
	t.Cleanup(func() { newWpsRestyClient = previous })
}

func stubNoopWpsStorageSave(t *testing.T) {
	t.Helper()
	stubWpsStorageSave(t, func(driver.Driver) {})
}

func nwafuMockCreds() Addition {
	return Addition{
		NWAFUUsername:   nwafuMockUsername,
		NWAFUPassword:   nwafuMockPassword,
		NWAFUTOTPSecret: nwafuMockTOTP,
		Mode:            "Business",
	}
}
