package wps

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	cookiepkg "github.com/OpenListTeam/OpenList/v4/pkg/cookie"
	log "github.com/sirupsen/logrus"
)

// The direct NWAFU login is a pure-HTTP reimplementation of the official
// WPS "专属账号" (company_code=nwafu) SSO flow:
//
//	account.wps.cn/p/oauth/url
//	  -> authserver.nwafu.edu.cn CAS username/password (RSA/AES JS encryption)
//	  -> reAuthCheck (TOTP OTP, type 10)
//	  -> CAS service ticket -> account.wps.cn/permit/ssoafterlogin.html
//	  -> account.wps.cn/api/v4/oauth/plus/verify_active (csrf)
//	  -> account.wps.cn/api/v3/login/users
//	  -> account.wps.cn/passport/secure/api/login (slv=none)
//	  -> account.wps.cn/api/v3/islogin (session cookies issued by the last call)
//
// All endpoints are package variables so unit tests can point them at an
// httptest server; the defaults are the official production hosts.
var (
	nwafuWPSBaseURL  = "https://account.wps.cn"
	nwafuAuthBaseURL = "https://authserver.nwafu.edu.cn"
	nwafuIsLoginURL  = "https://account.wps.cn/api/v3/islogin"

	// nwafuNow is replaceable in tests so TOTP generation and cookie
	// expiration are deterministic.
	nwafuNow = time.Now
	// nwafuRandReader feeds the random IV / plaintext prefix / csrf values.
	nwafuRandReader io.Reader = rand.Reader
	// nwafuLoginHTTPTransport lets tests route the fixed production hosts to an
	// httptest TLS server without changing any URL in the login flow.
	nwafuLoginHTTPTransport http.RoundTripper

	nwafuLoginMaxAttempts    = 3
	nwafuLoginRetryDelay     = 2 * time.Second
	nwafuLoginMaxRetryDelay  = 10 * time.Second
	nwafuLoginAttemptTimeout = 90 * time.Second
	nwafuLoginMaxBodyBytes   = int64(8 << 20)
	nwafuLoginMaxRedirects   = 12
	nwafuTOTPPeriod          = int64(30)
	nwafuTOTPFreshWindow     = 8 * time.Second
	nwafuTOTPRetrySleep      = 800 * time.Millisecond
	nwafuTOTPSkewOffsets     = []int{0, -1, 1}
	nwafuTOTPDigits          = 6
	// nwafuWaitNextTOTPWindow waits for the start of a fresh TOTP window. The
	// campus CAS treats a TOTP code as single use: once a login (or a rejected
	// attempt) has used the current window's code, the same code cannot be
	// reused, so retries and rapid re-logins must wait for the next window.
	nwafuWaitNextTOTPWindow   = nwafuDefaultWaitNextTOTPWindow
	nwafuWPSAuthRetryCount    = 1
	nwafuWPSAuthRetryWaitTime = 500 * time.Millisecond
)

const (
	nwafuCompanyCode     = "nwafu"
	nwafuEncryptCharset  = "ABCDEFGHJKMNPQRSTWXYZabcdefhijkmnprstwxyz2345678"
	nwafuLoginUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/160.0.0.0 Safari/537.36"
	nwafuOTPReAuthType   = "10"
	nwafuLoginPath       = "/authserver/login"
	nwafuReAuthViewMark  = "reAuthLoginView"
	nwafuSSOCallbackMark = "/permit/ssoafterlogin.html"
)

// nwafuLoginError classifies a failed login attempt. Non-retryable errors
// (for example rejected credentials) stop the bounded retry loop immediately.
type nwafuLoginError struct {
	Step      string
	Err       error
	Retryable bool
}

func (e *nwafuLoginError) Error() string {
	if e.Step == "" {
		return e.Err.Error()
	}
	return fmt.Sprintf("NWAFU login step %s: %v", e.Step, e.Err)
}

func (e *nwafuLoginError) Unwrap() error { return e.Err }

func nwafuErrorf(step string, retryable bool, format string, args ...interface{}) error {
	return &nwafuLoginError{Step: step, Retryable: retryable, Err: fmt.Errorf(format, args...)}
}

func nwafuWrapError(step string, retryable bool, err error) error {
	if err == nil {
		return nil
	}
	return &nwafuLoginError{Step: step, Retryable: retryable, Err: err}
}

func nwafuBodySnippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 240 {
		s = s[:240] + "..."
	}
	return s
}

// ---- Addition helpers -------------------------------------------------------

func (d *Wps) nwafuUsername() string {
	return strings.TrimSpace(d.NWAFUUsername)
}

func (d *Wps) nwafuTOTPSecret() string {
	return strings.TrimSpace(d.NWAFUTOTPSecret)
}

// hasNWAFUCredentials reports whether a complete NWAFU login is configured.
func (d *Wps) hasNWAFUCredentials() bool {
	return d.nwafuUsername() != "" && d.NWAFUPassword != "" && d.nwafuTOTPSecret() != ""
}

// nwafuCredentialsIncomplete reports whether some, but not all, NWAFU fields
// are filled in. It is used to return a useful Init error instead of the
// cookie-only "cookie is empty" message.
func (d *Wps) nwafuCredentialsIncomplete() bool {
	if d.hasNWAFUCredentials() {
		return false
	}
	return d.nwafuUsername() != "" || d.NWAFUPassword != "" || d.nwafuTOTPSecret() != ""
}

// ---- TOTP (RFC 6238, HMAC-SHA1, 30s, 6 digits) ------------------------------

func nwafuDecodeTOTPSecret(secret string) ([]byte, error) {
	cleaned := strings.ToUpper(strings.TrimSpace(secret))
	cleaned = strings.NewReplacer(" ", "", "-", "", "\t", "", "\n", "", "\r", "").Replace(cleaned)
	cleaned = strings.TrimRight(cleaned, "=")
	if cleaned == "" {
		return nil, errors.New("empty TOTP secret")
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(cleaned)
	if err != nil {
		return nil, fmt.Errorf("invalid base32 TOTP secret: %w", err)
	}
	if len(key) == 0 {
		return nil, errors.New("empty TOTP secret")
	}
	return key, nil
}

func nwafuHOTP(key []byte, counter uint64, digits int) string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, value%mod)
}

// nwafuTOTPCodeAt returns the TOTP for a secret at time t, shifted by offset
// 30-second steps. A negative offset looks one window into the past.
func nwafuTOTPCodeAt(secret string, t time.Time, offset int) (string, error) {
	key, err := nwafuDecodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	period := nwafuTOTPPeriod
	if period <= 0 {
		period = 30
	}
	counter := t.Unix() / period
	if counter+int64(offset) < 0 {
		return "", errors.New("TOTP counter is negative")
	}
	return nwafuHOTP(key, uint64(counter+int64(offset)), nwafuTOTPDigits), nil
}

func nwafuSleep(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func nwafuDefaultWaitNextTOTPWindow(ctx context.Context) error {
	period := nwafuTOTPPeriod
	if period <= 0 {
		period = 30
	}
	now := nwafuNow()
	wait := time.Duration(period-now.Unix()%period)*time.Second + 500*time.Millisecond
	return nwafuSleep(ctx, wait)
}

// nwafuTOTPUsage remembers which 30 second TOTP windows have already been
// consumed by a successful reAuthSubmit. NWAFU rejects a reused code
// ("你已输入错误令牌..."), so a second login inside the same window has to wait
// for the next window instead of submitting the same six digits again.
var nwafuTOTPUsage = struct {
	sync.Mutex
	windows map[int64]struct{}
}{windows: make(map[int64]struct{})}

func nwafuTOTPWindowFor(t time.Time) int64 {
	period := nwafuTOTPPeriod
	if period <= 0 {
		period = 30
	}
	return t.Unix() / period
}

func nwafuMarkTOTPWindowUsed(window int64) {
	nwafuTOTPUsage.Lock()
	defer nwafuTOTPUsage.Unlock()
	if nwafuTOTPUsage.windows == nil {
		nwafuTOTPUsage.windows = make(map[int64]struct{})
	}
	nwafuTOTPUsage.windows[window] = struct{}{}
}

func nwafuIsTOTPWindowUsed(window int64) bool {
	nwafuTOTPUsage.Lock()
	defer nwafuTOTPUsage.Unlock()
	_, used := nwafuTOTPUsage.windows[window]
	return used
}

func nwafuResetTOTPUsage() {
	nwafuTOTPUsage.Lock()
	defer nwafuTOTPUsage.Unlock()
	nwafuTOTPUsage.windows = make(map[int64]struct{})
}

// nwafuNextTOTPCode waits for a fresh 30 second window when the current one
// is about to roll over, so the code cannot expire while the submit request
// is in flight.
func nwafuNextTOTPCode(ctx context.Context, secret string) (string, error) {
	period := nwafuTOTPPeriod
	if period <= 0 {
		period = 30
	}
	now := nwafuNow()
	remain := time.Duration(period-now.Unix()%period) * time.Second
	if nwafuTOTPFreshWindow > 0 && remain < nwafuTOTPFreshWindow {
		if err := nwafuSleep(ctx, remain+500*time.Millisecond); err != nil {
			return "", err
		}
		now = nwafuNow()
	}
	if nwafuIsTOTPWindowUsed(nwafuTOTPWindowFor(now)) {
		if err := nwafuWaitNextTOTPWindow(ctx); err != nil {
			return "", err
		}
		now = nwafuNow()
	}
	return nwafuTOTPCodeAt(secret, now, 0)
}

// ---- CAS password encryption ------------------------------------------------

func nwafuRandomChars(n int) (string, error) {
	if n <= 0 {
		return "", nil
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(nwafuRandReader, raw); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	out := make([]byte, n)
	for i, b := range raw {
		out[i] = nwafuEncryptCharset[int(b)%len(nwafuEncryptCharset)]
	}
	return string(out), nil
}

// nwafuEncryptPassword mirrors the CAS login page's encrypt.js:
// AES-CBC/PKCS#7, key = pwdEncryptSalt, IV = random 16 chars, plaintext =
// random 64 chars + password, Base64 encoded.
func nwafuEncryptPassword(password, salt string) (string, error) {
	key := []byte(strings.TrimSpace(salt))
	if len(key) != aes.BlockSize {
		return "", fmt.Errorf("unexpected pwdEncryptSalt length %d, want %d", len(key), aes.BlockSize)
	}
	iv, err := nwafuRandomChars(aes.BlockSize)
	if err != nil {
		return "", err
	}
	prefix, err := nwafuRandomChars(64)
	if err != nil {
		return "", err
	}
	plain := []byte(prefix + password)
	padLen := aes.BlockSize - len(plain)%aes.BlockSize
	padded := make([]byte, 0, len(plain)+padLen)
	padded = append(padded, plain...)
	for i := 0; i < padLen; i++ {
		padded = append(padded, byte(padLen))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, []byte(iv)).CryptBlocks(out, padded)
	return base64.StdEncoding.EncodeToString(out), nil
}

// ---- CAS page parsing -------------------------------------------------------

var (
	nwafuTagAttrRe = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	nwafuInputRe   = regexp.MustCompile(`(?i)<input\b[^>]*>`)
	nwafuReAuthRe  = regexp.MustCompile(`var\s+reAuthParams\s*=\s*`)
	nwafuCASErrRe  = regexp.MustCompile(`(?s)<span[^>]*id=["']showErrorTip["'][^>]*>(.*?)</span>`)
	nwafuTagRe     = regexp.MustCompile(`<[^>]+>`)
)

// nwafuCASErrorMessage extracts the human readable error shown in the CAS
// login page's #showErrorTip element (for example "账号已冻结..." or
// "用户名或密码错误"). It is used to report a useful login error without
// dumping the whole HTML page.
func nwafuCASErrorMessage(body []byte) string {
	if m := nwafuCASErrRe.FindSubmatch(body); len(m) == 2 {
		text := nwafuTagRe.ReplaceAllString(string(m[1]), " ")
		text = strings.Join(strings.Fields(html.UnescapeString(text)), " ")
		if text != "" {
			return text
		}
	}
	return ""
}

func nwafuParseAttrs(tag string) map[string]string {
	attrs := make(map[string]string)
	for _, m := range nwafuTagAttrRe.FindAllStringSubmatch(tag, -1) {
		name := strings.ToLower(m[1])
		value := m[2]
		if value == "" {
			value = m[3]
		}
		if value == "" {
			value = m[4]
		}
		if _, exists := attrs[name]; !exists {
			attrs[name] = html.UnescapeString(value)
		}
	}
	return attrs
}

// nwafuExtractFormInputs returns the input values of the form with id=formID.
func nwafuExtractFormInputs(page, formID string) map[string]string {
	lower := strings.ToLower(page)
	for search := 0; search < len(lower); {
		rel := strings.Index(lower[search:], "<form")
		if rel < 0 {
			break
		}
		start := search + rel
		tagEndRel := strings.Index(lower[start:], ">")
		if tagEndRel < 0 {
			break
		}
		tagEnd := start + tagEndRel
		attrs := nwafuParseAttrs(page[start : tagEnd+1])
		if attrs["id"] == formID {
			bodyStart := tagEnd + 1
			bodyEnd := len(page)
			if closeRel := strings.Index(lower[bodyStart:], "</form>"); closeRel >= 0 {
				bodyEnd = bodyStart + closeRel
			}
			inputs := make(map[string]string)
			for _, tag := range nwafuInputRe.FindAllString(page[bodyStart:bodyEnd], -1) {
				a := nwafuParseAttrs(tag)
				name := a["name"]
				if name == "" {
					name = a["id"]
				}
				if name == "" {
					continue
				}
				if _, exists := inputs[name]; !exists {
					inputs[name] = a["value"]
				}
			}
			return inputs
		}
		search = tagEnd + 1
	}
	return nil
}

type nwafuReAuthParams struct {
	IsMultifactor  string
	IsSleepAccount string
	ReAuthType     string
	Service        string
}

func nwafuAnyString(v interface{}) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// nwafuParseReAuthParams extracts `var reAuthParams = {...}` from the MFA page.
func nwafuParseReAuthParams(page string) (*nwafuReAuthParams, error) {
	loc := nwafuReAuthRe.FindStringIndex(page)
	if loc == nil {
		return nil, errors.New("reAuthParams not found on MFA page")
	}
	rest := page[loc[1]:]
	brace := strings.Index(rest, "{")
	if brace < 0 {
		return nil, errors.New("reAuthParams JSON object not found on MFA page")
	}
	dec := json.NewDecoder(strings.NewReader(rest[brace:]))
	dec.UseNumber()
	var raw map[string]interface{}
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse reAuthParams: %w", err)
	}
	return &nwafuReAuthParams{
		IsMultifactor:  nwafuAnyString(raw["isMultifactor"]),
		IsSleepAccount: nwafuAnyString(raw["isSleepAccount"]),
		ReAuthType:     nwafuAnyString(raw["reAuthType"]),
		Service:        nwafuAnyString(raw["service"]),
	}, nil
}

// ---- HTTP session for the login flow ----------------------------------------

type nwafuHTTPResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	URL        string
}

type nwafuRequestOptions struct {
	form    url.Values
	json    interface{}
	headers map[string]string
	follow  bool
}

type nwafuSession struct {
	client *http.Client
	jar    *nwafuCookieJar
}

func newNWAFUSession() *nwafuSession {
	jar := newNWAFUCookieJar()
	client := &http.Client{
		Jar:       jar,
		Transport: nwafuLoginHTTPTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &nwafuSession{client: client, jar: jar}
}

func (s *nwafuSession) doOnce(ctx context.Context, method, rawURL string, opts nwafuRequestOptions) (*nwafuHTTPResponse, error) {
	var body io.Reader
	contentType := ""
	if opts.form != nil {
		body = strings.NewReader(opts.form.Encode())
		contentType = "application/x-www-form-urlencoded; charset=UTF-8"
	} else if opts.json != nil {
		payload, err := json.Marshal(opts.json)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(payload)
		contentType = "application/json; charset=UTF-8"
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", nwafuLoginUserAgent)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	req.Header.Set("Accept", "*/*")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range opts.headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, nwafuLoginMaxBodyBytes))
	if err != nil {
		return nil, err
	}
	return &nwafuHTTPResponse{
		StatusCode: resp.StatusCode,
		Header:     resp.Header,
		Body:       data,
		URL:        resp.Request.URL.String(),
	}, nil
}

// do performs one request and, when opts.follow is set, manually follows
// redirects with GET requests (capturing Set-Cookie values from every hop).
func (s *nwafuSession) do(ctx context.Context, method, rawURL string, opts nwafuRequestOptions) (*nwafuHTTPResponse, error) {
	current := rawURL
	nextMethod := method
	nextOpts := opts
	for hop := 0; ; hop++ {
		resp, err := s.doOnce(ctx, nextMethod, current, nextOpts)
		if err != nil {
			return nil, err
		}
		if !opts.follow || resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return resp, nil
		}
		location := strings.TrimSpace(resp.Header.Get("Location"))
		if location == "" {
			return resp, nil
		}
		if hop >= nwafuLoginMaxRedirects {
			return nil, fmt.Errorf("too many redirects (last %s)", nwafuRedactURL(current))
		}
		next, err := nwafuResolveURL(current, location)
		if err != nil {
			return nil, err
		}
		current = next
		nextMethod = http.MethodGet
		nextOpts = nwafuRequestOptions{headers: nwafuRedirectHeaders(opts.headers)}
	}
}

func nwafuRedirectHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		switch strings.ToLower(k) {
		case "content-type", "x-csrftoken", "x-requested-with", "origin":
			continue
		}
		out[k] = v
	}
	return out
}

func nwafuResolveURL(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	return b.ResolveReference(r).String(), nil
}

// nwafuRedactURL strips one-time CAS tickets from URLs before logging.
func nwafuRedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	if q.Get("ticket") != "" {
		q.Set("ticket", "REDACTED")
		u.RawQuery = q.Encode()
	}
	if len(u.String()) > 300 {
		return u.String()[:300] + "..."
	}
	return u.String()
}

func nwafuStatusError(step string, resp *nwafuHTTPResponse, what string) error {
	retryable := resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout
	return nwafuErrorf(step, retryable, "%s: HTTP %d: %s", what, resp.StatusCode, nwafuBodySnippet(resp.Body))
}

func nwafuIsJSONResponse(resp *nwafuHTTPResponse) bool {
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	return strings.Contains(ct, "json") || bytes.HasPrefix(bytes.TrimSpace(resp.Body), []byte("{"))
}

// ---- Login flow -------------------------------------------------------------

type nwafuLoginResult struct {
	CookieHeader string
	CookieNames  []string
	CookieValues map[string]string
	RenewalDelay time.Duration
	IsPersonal   bool
	IsCompany    bool
	CompanyID    int64
	UserID       int64
}

type nwafuOAuthURLResponse struct {
	Result string `json:"result"`
	URL    string `json:"url"`
	Msg    string `json:"msg"`
}

type nwafuVerifyActiveResponse struct {
	Result string `json:"result"`
	CB     string `json:"cb"`
	SSID   string `json:"ssid"`
	Msg    string `json:"msg"`
}

type nwafuLoginUser struct {
	UserID           json.RawMessage `json:"userid"`
	Nickname         string          `json:"nickname"`
	DefaultSelect    bool            `json:"default_select"`
	IsCompanyAccount bool            `json:"is_company_account"`
	IsLogin          bool            `json:"is_login"`
	IsCurrent        bool            `json:"is_current"`
	Status           json.RawMessage `json:"status"`
}

type nwafuLoginUsersResponse struct {
	Result string           `json:"result"`
	Msg    string           `json:"msg"`
	Users  []nwafuLoginUser `json:"users"`
}

type nwafuPassportLoginRequest struct {
	UserIDs    []json.RawMessage `json:"user_ids"`
	SSID       string            `json:"ssid"`
	From       string            `json:"from"`
	Page       string            `json:"page"`
	AppendOnly bool              `json:"append_only"`
	SLV        string            `json:"slv"`
}

type nwafuPassportLoginResponse struct {
	Result string `json:"result"`
	Msg    string `json:"msg"`
	Error  string `json:"error"`
	Data   struct {
		Callback         string `json:"callback"`
		IsCompanyAccount bool   `json:"is_company_account"`
		CompanyID        int64  `json:"companyid"`
		UserID           int64  `json:"userid"`
		Changepwd        bool   `json:"changepwd"`
	} `json:"data"`
}

type nwafuIsLoginResponse struct {
	Result           string `json:"result"`
	Msg              string `json:"msg"`
	UserID           int64  `json:"userid"`
	CompanyID        int64  `json:"companyid"`
	IsCompanyAccount bool   `json:"is_company_account"`
	LoginMode        string `json:"loginmode"`
}

func nwafuSelectUser(users []nwafuLoginUser, mode string) (*nwafuLoginUser, error) {
	if len(users) == 0 {
		return nil, errors.New("login/users returned no account")
	}
	// The account page preselects the default user. With a single user (the
	// typical campus SSO account) there is nothing to choose.
	for i := range users {
		if users[i].DefaultSelect {
			return &users[i], nil
		}
	}
	if len(users) == 1 {
		return &users[0], nil
	}
	wantCompany := strings.EqualFold(strings.TrimSpace(mode), "Business")
	for i := range users {
		if users[i].IsCompanyAccount == wantCompany {
			return &users[i], nil
		}
	}
	return &users[0], nil
}

func nwafuRawID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	return s
}

func nwafuRawInt64(raw json.RawMessage) int64 {
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		n, _ = strconv.ParseInt(strings.TrimSpace(str), 10, 64)
		return n
	}
	return 0
}

func nwafuDecodeStateLT(state string) string {
	if state == "" {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(state)
	if err != nil {
		if decoded, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(state, "=")); err != nil {
			return ""
		}
	}
	q, err := url.ParseQuery(string(decoded))
	if err != nil {
		return ""
	}
	return q.Get("lt")
}

// nwafuLoginAttempt runs one complete headless NWAFU -> WPS login and checks
// the resulting session with account.wps.cn/api/v3/islogin.
func nwafuLoginAttempt(ctx context.Context, username, password, totpSecret, mode string) (*nwafuLoginResult, error) {
	return nwafuLoginAttemptWithImageHelper(ctx, username, password, totpSecret, mode, "")
}

// nwafuLoginAttemptWithImageHelper is nwafuLoginAttempt with an optional
// explicit path to the native YOLO image-captcha helper (Addition field
// nwafu_captcha_yolo_cmd). When empty, the helper is resolved from
// NWAFU_CAPTCHA_YOLO_CMD/OPENLIST_NWAFU_YOLO or auto-discovered under
// tools/captcha-yolo/bin. It is only used for captchaSwitch=1.
func nwafuLoginAttemptWithImageHelper(ctx context.Context, username, password, totpSecret, mode, imageHelper string) (*nwafuLoginResult, error) {
	wpsBase := strings.TrimRight(nwafuWPSBaseURL, "/")
	authBase := strings.TrimRight(nwafuAuthBaseURL, "/")
	sess := newNWAFUSession()

	// 1. WPS SSO initiation. Visiting the account home seeds the wps.cn cookies
	// (including csrf on some deployments) exactly like a browser would.
	if resp, err := sess.do(ctx, http.MethodGet, wpsBase+"/", nwafuRequestOptions{follow: true}); err != nil {
		return nil, nwafuWrapError("init", true, err)
	} else if resp.StatusCode >= 400 {
		return nil, nwafuStatusError("init", resp, "account home")
	}

	// 2. Ask the WPS account service for the NWAFU SSO login URL.
	oauthQuery := url.Values{}
	oauthQuery.Set("action", "verify")
	oauthQuery.Set("utype", "plus")
	oauthQuery.Set("lt", "applogin")
	oauthQuery.Set("keeponline", "1")
	oauthQuery.Set("company_code", nwafuCompanyCode)
	oauthQuery.Set("cb", wpsBase+"/v1/verifycallbackapp?lt=applogin&cb=")
	oauthResp, err := sess.do(ctx, http.MethodGet, wpsBase+"/p/oauth/url?"+oauthQuery.Encode(), nwafuRequestOptions{})
	if err != nil {
		return nil, nwafuWrapError("oauth/url", true, err)
	}
	if oauthResp.StatusCode != http.StatusOK {
		return nil, nwafuStatusError("oauth/url", oauthResp, "request NWAFU SSO url")
	}
	var oauth nwafuOAuthURLResponse
	if err := json.Unmarshal(oauthResp.Body, &oauth); err != nil {
		return nil, nwafuErrorf("oauth/url", false, "invalid JSON response: %v", err)
	}
	if oauth.Result != "ok" || strings.TrimSpace(oauth.URL) == "" {
		return nil, nwafuErrorf("oauth/url", false, "unexpected response (result=%q msg=%q)", oauth.Result, oauth.Msg)
	}
	loginURL, err := nwafuResolveURL(wpsBase+"/", oauth.URL)
	if err != nil {
		return nil, nwafuErrorf("oauth/url", false, "invalid SSO url: %v", err)
	}

	// 3. Fetch the CAS unified authentication login page and read the pwdFromId
	// form fields (execution, lt, pwdEncryptSalt, ...).
	loginPage, err := sess.do(ctx, http.MethodGet, loginURL, nwafuRequestOptions{follow: true})
	if err != nil {
		return nil, nwafuWrapError("cas-login-page", true, err)
	}
	if loginPage.StatusCode != http.StatusOK {
		return nil, nwafuStatusError("cas-login-page", loginPage, "fetch CAS login page")
	}
	loginPageURL := loginPage.URL
	formInputs := nwafuExtractFormInputs(string(loginPage.Body), "pwdFromId")
	if formInputs == nil {
		return nil, nwafuErrorf("cas-login-page", false, "CAS password form not found; page changed or risk challenge")
	}
	execution := strings.TrimSpace(formInputs["execution"])
	salt := strings.TrimSpace(formInputs["pwdEncryptSalt"])
	if execution == "" || salt == "" {
		return nil, nwafuErrorf("cas-login-page", false, "CAS login form is missing execution or pwdEncryptSalt")
	}

	// 4. Submit the encrypted password. A successful password step redirects
	// to the reAuthLoginView MFA page. CAS may require a captcha first:
	// captchaSwitch=2 is the in-process jigsaw slider; captchaSwitch=1 is the
	// legacy 4-character JPEG solved by the one-shot native YOLO/ONNX Runtime
	// helper. checkNeedCaptcha is a best-effort hint, and a captcha-worded
	// password rejection with a refreshed form is retried after solving a
	// fresh challenge on the rotated execution/salt (and, when the page says
	// switch=1, a new getCaptcha image). Plain wrong credentials are never
	// retried, to conserve the bad-credential budget.
	captchaCfg := nwafuCaptchaConfigFromEnv()
	imageCaptchaCfg := nwafuImageCaptchaConfigFromEnv()
	forceCaptcha := captchaCfg.Force
	currentPage := string(loginPage.Body)
	loginPostURL := authBase + nwafuLoginPath
	// The same bounded attempt budget covers slider challenges and image
	// captcha refresh/retry: each retry fetches a brand-new image.
	maxPasswordAttempts := captchaCfg.MaxAttempts
	if maxPasswordAttempts < 1 {
		maxPasswordAttempts = nwafuCaptchaDefaultMaxAttempts
	}
	var reauthURL string
	passwordAccepted := false
	for attempt := 1; attempt <= maxPasswordAttempts; attempt++ {
		if attempt > 1 {
			// A rejected POST returns a refreshed login form with a rotated
			// execution token and pwdEncryptSalt. Always re-read them.
			formInputs = nwafuExtractFormInputs(currentPage, "pwdFromId")
			execution = ""
			salt = ""
			if formInputs != nil {
				execution = strings.TrimSpace(formInputs["execution"])
				salt = strings.TrimSpace(formInputs["pwdEncryptSalt"])
			}
			if execution == "" || salt == "" {
				return nil, nwafuErrorf("cas-password", false, "refreshed CAS login form is missing execution or pwdEncryptSalt")
			}
		}
		cllt := strings.TrimSpace(formInputs["cllt"])
		if cllt == "" {
			cllt = "userNameLogin"
		}
		dllt := strings.TrimSpace(formInputs["dllt"])
		if dllt == "" {
			dllt = "generalLogin"
		}
		encryptedPassword, err := nwafuEncryptPassword(password, salt)
		if err != nil {
			return nil, nwafuErrorf("cas-encrypt", false, "encrypt password: %v", err)
		}

		precheck, precheckErr := nwafuCheckNeedCaptcha(ctx, sess, authBase, username, loginPageURL)
		precheckFailed := precheckErr != nil
		needsCaptcha := forceCaptcha || (precheckErr == nil && precheck)
		if precheckFailed {
			nwafuCaptchaTracef(captchaCfg, "checkNeedCaptcha unavailable; deferring to login response: %v", precheckErr)
		}
		captchaSwitch := nwafuParseCaptchaSwitch(currentPage)
		captchaAnswer := ""
		if needsCaptcha {
			if captchaSwitch == 1 {
				answer, err := nwafuSolveImageCaptcha(ctx, sess, authBase, imageCaptchaCfg, imageHelper, loginPageURL, captchaCfg.Trace)
				if err != nil {
					return nil, err
				}
				captchaAnswer = answer
			} else {
				if !captchaCfg.SolveSlider {
					return nil, nwafuErrorf("cas-captcha", false, "NWAFU CAS requires a slider captcha but automatic solving is disabled (unset NWAFU_CAPTCHA_SLIDER or set it to on)")
				}
				if err := nwafuSolveSliderCaptcha(ctx, sess, authBase, captchaCfg, loginPageURL); err != nil {
					return nil, err
				}
			}
		}

		passwordForm := url.Values{}
		passwordForm.Set("_eventId", "submit")
		passwordForm.Set("username", username)
		passwordForm.Set("password", encryptedPassword)
		passwordForm.Set("captcha", captchaAnswer)
		passwordForm.Set("cllt", cllt)
		passwordForm.Set("dllt", dllt)
		passwordForm.Set("lt", formInputs["lt"])
		passwordForm.Set("execution", execution)
		pwResp, err := sess.do(ctx, http.MethodPost, loginPostURL, nwafuRequestOptions{
			form:    passwordForm,
			headers: map[string]string{"Referer": loginPageURL, "Origin": authBase},
		})
		if err != nil {
			return nil, nwafuWrapError("cas-password", true, err)
		}
		location := strings.TrimSpace(pwResp.Header.Get("Location"))
		if pwResp.StatusCode < 300 || pwResp.StatusCode >= 400 || location == "" {
			detail := nwafuCASErrorMessage(pwResp.Body)
			if detail == "" {
				detail = nwafuBodySnippet(pwResp.Body)
			}
			refreshedPage := string(pwResp.Body)
			refreshedInputs := nwafuExtractFormInputs(refreshedPage, "pwdFromId")
			refreshedForm := refreshedInputs != nil &&
				strings.TrimSpace(refreshedInputs["execution"]) != "" &&
				strings.TrimSpace(refreshedInputs["pwdEncryptSalt"]) != ""
			if nwafuShouldRetryPasswordWithCaptcha(attempt, maxPasswordAttempts, refreshedForm, precheckFailed, detail) {
				// The next iteration re-parses captchaSwitch from the refreshed
				// page; with switch=1 it fetches a new image, otherwise it
				// solves a new slider. Disabled-mode errors are reported there.
				nwafuCaptchaTracef(captchaCfg, "password POST rejected (%s); retrying on the refreshed form with a forced captcha solve", detail)
				currentPage = refreshedPage
				forceCaptcha = true
				continue
			}
			retryable := pwResp.StatusCode >= 500
			if detail != "" && (strings.Contains(detail, "冻结") || strings.Contains(detail, "锁定") ||
				strings.Contains(detail, "验证码") || strings.Contains(detail, "密码错误") ||
				strings.Contains(detail, "认证失败")) {
				// Credential/account/captcha errors are not transient; retrying
				// immediately only burns attempts (or wrong-TOTP counters).
				retryable = false
			}
			return nil, nwafuErrorf("cas-password", retryable, "CAS password POST was not redirected to MFA: HTTP %d: %s", pwResp.StatusCode, detail)
		}
		resolvedURL, err := nwafuResolveURL(pwResp.URL, location)
		if err != nil {
			return nil, nwafuErrorf("cas-password", false, "invalid MFA redirect: %v", err)
		}
		if !strings.Contains(resolvedURL, nwafuReAuthViewMark) {
			return nil, nwafuErrorf("cas-password", false, "unexpected redirect after CAS password (not MFA view): %s", nwafuRedactURL(resolvedURL))
		}
		reauthURL = resolvedURL
		passwordAccepted = true
		break
	}
	if !passwordAccepted {
		return nil, nwafuErrorf("cas-password", false, "CAS password login failed after %d attempt(s)", maxPasswordAttempts)
	}

	// 5. Load the MFA page and extract reAuthParams.
	mfaPage, err := sess.do(ctx, http.MethodGet, reauthURL, nwafuRequestOptions{follow: true})
	if err != nil {
		return nil, nwafuWrapError("mfa-page", true, err)
	}
	if mfaPage.StatusCode != http.StatusOK {
		return nil, nwafuStatusError("mfa-page", mfaPage, "fetch MFA page")
	}
	reauthParams, err := nwafuParseReAuthParams(string(mfaPage.Body))
	if err != nil {
		return nil, nwafuErrorf("mfa-page", false, "%v", err)
	}
	if reauthParams.IsSleepAccount != "" && reauthParams.IsSleepAccount != "0" {
		return nil, nwafuErrorf("mfa-page", false, "unexpected isSleepAccount=%q; different trust flow is required", reauthParams.IsSleepAccount)
	}
	if reauthParams.Service == "" {
		return nil, nwafuErrorf("mfa-page", false, "reAuthParams is missing service")
	}
	isMultifactor := reauthParams.IsMultifactor
	if isMultifactor == "" {
		isMultifactor = "true"
	}
	xhrHeaders := map[string]string{
		"Referer":          mfaPage.URL,
		"Origin":           authBase,
		"X-Requested-With": "XMLHttpRequest",
		"Accept":           "application/json, text/javascript, */*; q=0.01",
	}

	// 6. The MFA page defaults to another factor (WeChat); switch to OTP (10)
	// unless it already is OTP.
	if reauthParams.ReAuthType != nwafuOTPReAuthType {
		switchForm := url.Values{}
		switchForm.Set("isMultifactor", isMultifactor)
		switchForm.Set("reAuthType", nwafuOTPReAuthType)
		switchForm.Set("service", reauthParams.Service)
		swResp, err := sess.do(ctx, http.MethodPost, authBase+"/authserver/reAuthCheck/changeReAuthType.do", nwafuRequestOptions{
			form:    switchForm,
			headers: xhrHeaders,
		})
		if err != nil {
			return nil, nwafuWrapError("mfa-switch-otp", true, err)
		}
		if swResp.StatusCode != http.StatusOK {
			return nil, nwafuStatusError("mfa-switch-otp", swResp, "switch MFA factor to OTP")
		}
		var sw struct {
			Code    string          `json:"code"`
			Message json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal(swResp.Body, &sw); err != nil || sw.Code != "1" {
			return nil, nwafuErrorf("mfa-switch-otp", false, "switch to OTP failed: %s", nwafuBodySnippet(swResp.Body))
		}
	}

	// 7. Submit the RFC 6238 TOTP. Try the current step and ±1 step to tolerate
	// a small clock skew, matching the login page's behavior.
	otpCode, err := nwafuNextTOTPCode(ctx, totpSecret)
	if err != nil {
		return nil, nwafuErrorf("totp", false, "generate TOTP: %v", err)
	}
	otpSucceeded := false
	var lastOTPBody string
	var lastOTPStatus int
	var usedOTPWindow int64
	for idx, offset := range nwafuTOTPSkewOffsets {
		code := otpCode
		if offset != 0 {
			code, err = nwafuTOTPCodeAt(totpSecret, nwafuNow(), offset)
			if err != nil {
				return nil, nwafuErrorf("totp", false, "generate TOTP: %v", err)
			}
		}
		submitForm := url.Values{}
		submitForm.Set("service", reauthParams.Service)
		submitForm.Set("reAuthType", nwafuOTPReAuthType)
		submitForm.Set("isMultifactor", isMultifactor)
		submitForm.Set("password", "")
		submitForm.Set("dynamicCode", "")
		submitForm.Set("uuid", "")
		submitForm.Set("answer1", "")
		submitForm.Set("answer2", "")
		submitForm.Set("otpCode", code)
		submitForm.Set("skipTmpReAuth", "false")
		subResp, err := sess.do(ctx, http.MethodPost, authBase+"/authserver/reAuthCheck/reAuthSubmit.do", nwafuRequestOptions{
			form:    submitForm,
			headers: xhrHeaders,
		})
		if err != nil {
			return nil, nwafuWrapError("totp-submit", true, err)
		}
		lastOTPStatus = subResp.StatusCode
		lastOTPBody = string(subResp.Body)
		if subResp.StatusCode == http.StatusOK && strings.Contains(lastOTPBody, "reAuth_success") {
			otpSucceeded = true
			usedOTPWindow = nwafuTOTPWindowFor(nwafuNow()) + int64(offset)
			break
		}
		if idx+1 < len(nwafuTOTPSkewOffsets) {
			if err := nwafuSleep(ctx, nwafuTOTPRetrySleep); err != nil {
				return nil, err
			}
		}
	}
	if !otpSucceeded {
		return nil, nwafuErrorf("totp-submit", true, "TOTP rejected: HTTP %d: %s", lastOTPStatus, nwafuBodySnippet([]byte(lastOTPBody)))
	}
	// Remember the window whose code was consumed. A second login inside the
	// same 30 second window must wait for a fresh code (NWAFU rejects re-used
	// OTP values).
	nwafuMarkTOTPWindowUsed(usedOTPWindow)
	nwafuMarkTOTPWindowUsed(nwafuTOTPWindowFor(nwafuNow()))

	// 8. Obtain a CAS service ticket and load the WPS SSO bootstrap page. The
	// WPS callback URL carries code/state/from/logintype query values required
	// by verify_active.
	ticketResp, err := sess.do(ctx, http.MethodGet, authBase+nwafuLoginPath+"?service="+url.QueryEscape(reauthParams.Service), nwafuRequestOptions{})
	if err != nil {
		return nil, nwafuWrapError("cas-ticket", true, err)
	}
	ticketLocation := strings.TrimSpace(ticketResp.Header.Get("Location"))
	if ticketResp.StatusCode < 300 || ticketResp.StatusCode >= 400 || ticketLocation == "" {
		return nil, nwafuErrorf("cas-ticket", ticketResp.StatusCode >= 500, "CAS did not issue a service ticket: HTTP %d: %s", ticketResp.StatusCode, nwafuBodySnippet(ticketResp.Body))
	}
	callbackURL, err := nwafuResolveURL(ticketResp.URL, ticketLocation)
	if err != nil {
		return nil, nwafuErrorf("cas-ticket", false, "invalid callback redirect: %v", err)
	}
	if !strings.Contains(callbackURL, nwafuSSOCallbackMark) {
		return nil, nwafuErrorf("cas-ticket", false, "unexpected WPS callback URL: %s", nwafuRedactURL(callbackURL))
	}
	callbackQuery, err := url.ParseQuery(mustURLQuery(callbackURL))
	if err != nil {
		return nil, nwafuErrorf("cas-ticket", false, "invalid callback query: %v", err)
	}
	if _, err := sess.do(ctx, http.MethodGet, callbackURL, nwafuRequestOptions{follow: true}); err != nil {
		return nil, nwafuWrapError("sso-callback", true, err)
	}

	// 9. Exchange the CAS ticket for a WPS login verification ssid. The csrf
	// cookie is generated client side by common.js (32 chars from its alphabet)
	// and sent both as the cookie and the form/X-CSRFToken value.
	csrf, err := nwafuRandomChars(32)
	if err != nil {
		return nil, nwafuErrorf("verify-active", false, "generate csrf: %v", err)
	}
	sess.jar.set(&http.Cookie{Name: "csrf", Value: csrf}, ".wps.cn", "/")
	verifyForm := url.Values{}
	for k, values := range callbackQuery {
		for _, v := range values {
			verifyForm.Add(k, v)
		}
	}
	verifyForm.Set("csrfmiddlewaretoken", csrf)
	verifyResp, err := sess.do(ctx, http.MethodPost, wpsBase+"/api/v4/oauth/plus/verify_active", nwafuRequestOptions{
		form: verifyForm,
		headers: map[string]string{
			"Referer":          callbackURL,
			"Origin":           wpsBase,
			"X-CSRFToken":      csrf,
			"X-Requested-With": "XMLHttpRequest",
			"Accept":           "application/json, text/javascript, */*; q=0.01",
		},
	})
	if err != nil {
		return nil, nwafuWrapError("verify-active", true, err)
	}
	if verifyResp.StatusCode != http.StatusOK {
		return nil, nwafuStatusError("verify-active", verifyResp, "exchange CAS ticket")
	}
	var verify nwafuVerifyActiveResponse
	if err := json.Unmarshal(verifyResp.Body, &verify); err != nil {
		return nil, nwafuErrorf("verify-active", false, "non-JSON response: HTTP %d: %s", verifyResp.StatusCode, nwafuBodySnippet(verifyResp.Body))
	}
	if verify.Result != "ok" || strings.TrimSpace(verify.SSID) == "" {
		return nil, nwafuErrorf("verify-active", false, "verify_active failed: %s", nwafuBodySnippet(verifyResp.Body))
	}
	ssid := strings.TrimSpace(verify.SSID)
	loginType := callbackQuery.Get("logintype")
	if loginType == "" {
		loginType = nwafuDecodeStateLT(callbackQuery.Get("state"))
	}
	if loginType == "" {
		loginType = "applogin"
	}
	from := callbackQuery.Get("from")

	// 10. Enumerate the WPS accounts bound to this campus identity.
	usersQuery := url.Values{}
	usersQuery.Set("ssid", ssid)
	usersQuery.Set("filter_rule", "normal")
	usersQuery.Set("check_rule", "second_phone")
	chooseAccountURL := wpsBase + "/v1/chooseaccount?ssid=" + url.QueryEscape(ssid)
	usersResp, err := sess.do(ctx, http.MethodGet, wpsBase+"/api/v3/login/users?"+usersQuery.Encode(), nwafuRequestOptions{
		headers: map[string]string{
			"Referer":          chooseAccountURL,
			"Origin":           wpsBase,
			"X-Requested-With": "XMLHttpRequest",
			"Accept":           "application/json, text/javascript, */*; q=0.01",
		},
	})
	if err != nil {
		return nil, nwafuWrapError("login-users", true, err)
	}
	if usersResp.StatusCode != http.StatusOK {
		return nil, nwafuStatusError("login-users", usersResp, "list WPS accounts")
	}
	var users nwafuLoginUsersResponse
	if err := json.Unmarshal(usersResp.Body, &users); err != nil {
		return nil, nwafuErrorf("login-users", false, "non-JSON response: HTTP %d: %s", usersResp.StatusCode, nwafuBodySnippet(usersResp.Body))
	}
	if users.Result != "ok" || len(users.Users) == 0 {
		return nil, nwafuErrorf("login-users", false, "login/users failed: %s", nwafuBodySnippet(usersResp.Body))
	}
	chosen, err := nwafuSelectUser(users.Users, mode)
	if err != nil {
		return nil, nwafuErrorf("login-users", false, "%v", err)
	}
	userID := strings.TrimSpace(nwafuRawID(chosen.UserID))
	if userID == "" {
		return nil, nwafuErrorf("login-users", false, "selected WPS account has no userid")
	}
	userIDRaw := chosen.UserID
	if !json.Valid(userIDRaw) {
		userIDRaw = json.RawMessage(strconv.Quote(userID))
	}

	// 11. Issue the WPS session. `slv: "none"` is accepted for this web flow
	// (no ECDSA device signature is needed); the response Set-Cookie values
	// are the actual WPS session (wps_sid, kso_sid, rtk, itk, exp, nexp, ...).
	passportPayload := nwafuPassportLoginRequest{
		UserIDs:    []json.RawMessage{userIDRaw},
		SSID:       ssid,
		From:       from,
		Page:       loginType,
		AppendOnly: false,
		SLV:        "none",
	}
	passportResp, err := sess.do(ctx, http.MethodPost, wpsBase+"/passport/secure/api/login", nwafuRequestOptions{
		json: passportPayload,
		headers: map[string]string{
			"Referer":          chooseAccountURL,
			"Origin":           wpsBase,
			"X-CSRFToken":      csrf,
			"X-Requested-With": "XMLHttpRequest",
			"Accept":           "application/json, text/javascript, */*; q=0.01",
		},
	})
	if err != nil {
		return nil, nwafuWrapError("passport-login", true, err)
	}
	if passportResp.StatusCode != http.StatusOK {
		return nil, nwafuStatusError("passport-login", passportResp, "issue WPS session")
	}
	var passport nwafuPassportLoginResponse
	if err := json.Unmarshal(passportResp.Body, &passport); err != nil {
		return nil, nwafuErrorf("passport-login", false, "non-JSON response: HTTP %d: %s", passportResp.StatusCode, nwafuBodySnippet(passportResp.Body))
	}
	if passport.Result != "ok" {
		msg := passport.Msg
		if msg == "" {
			msg = passport.Error
		}
		return nil, nwafuErrorf("passport-login", false, "passport login failed: result=%q msg=%q", passport.Result, msg)
	}

	// 12. Capture every WPS cookie issued during the whole flow and verify the
	// resulting session before publishing the new Cookie header.
	capture := sess.jar.captureWPS()
	if capture.Values["wps_sid"] == "" && capture.Values["kso_sid"] == "" {
		return nil, nwafuErrorf("capture-cookies", false, "WPS session cookies were not issued (captured: %s)", strings.Join(capture.Names, ","))
	}
	if len(capture.Header) > 0 {
		verifyReq, err := http.NewRequestWithContext(ctx, http.MethodGet, nwafuIsLoginURL, nil)
		if err != nil {
			return nil, nwafuErrorf("verify-session", false, "build islogin request: %v", err)
		}
		verifyReq.Header.Set("User-Agent", nwafuLoginUserAgent)
		verifyReq.Header.Set("Accept", "application/json")
		verifyReq.Header.Set("Cookie", capture.Header)
		verifyClient := &http.Client{Timeout: 30 * time.Second, Transport: nwafuLoginHTTPTransport}
		verifyResp, err := verifyClient.Do(verifyReq)
		if err != nil {
			return nil, nwafuWrapError("verify-session", true, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(verifyResp.Body, 1<<20))
		verifyResp.Body.Close()
		if readErr != nil {
			return nil, nwafuWrapError("verify-session", true, readErr)
		}
		if verifyResp.StatusCode != http.StatusOK {
			return nil, nwafuErrorf("verify-session", verifyResp.StatusCode >= 500, "islogin after login: HTTP %d: %s", verifyResp.StatusCode, nwafuBodySnippet(body))
		}
		var login nwafuIsLoginResponse
		if err := json.Unmarshal(body, &login); err != nil || login.Result != "ok" {
			return nil, nwafuErrorf("verify-session", false, "islogin after login failed: %s", nwafuBodySnippet(body))
		}
		_ = login
	}

	delay := nwafuRenewalDelayFromCookieHeader(capture.Header)
	return &nwafuLoginResult{
		CookieHeader: capture.Header,
		CookieNames:  capture.Names,
		CookieValues: capture.Values,
		RenewalDelay: delay,
		IsCompany:    passport.Data.IsCompanyAccount,
		IsPersonal:   !passport.Data.IsCompanyAccount,
		CompanyID:    passport.Data.CompanyID,
		UserID:       nwafuRawInt64(userIDRaw),
	}, nil
}

func mustURLQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.RawQuery
}

// nwafuRenewalDelayFromCookieHeader derives the next renewal schedule from
// exp/nexp cookie values returned by the login, falling back to the native
// default renewal delay.
func nwafuRenewalDelayFromCookieHeader(header string) time.Duration {
	cookies := cookiepkg.Parse(header)
	if len(cookies) == 0 {
		return wpsDefaultRenewalDelay
	}
	// renewalDelay only reads Name and Value.
	return renewalDelay(cookies)
}

// nwafuLogin runs the full NWAFU login with bounded retries and publishes the
// captured WPS session cookies (in memory + storage persistence).
func (d *Wps) nwafuLogin(ctx context.Context) (time.Duration, error) {
	if !d.hasNWAFUCredentials() {
		return 0, errors.New("NWAFU credentials are not configured")
	}
	d.nwafuMu.Lock()
	defer d.nwafuMu.Unlock()

	attempts := nwafuLoginMaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	delay := nwafuLoginRetryDelay
	var lastErr error
	tried := 0
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		tried = attempt
		attemptCtx := ctx
		cancel := func() {}
		if nwafuLoginAttemptTimeout > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, nwafuLoginAttemptTimeout)
		}
		result, err := nwafuLoginAttemptWithImageHelper(attemptCtx, d.nwafuUsername(), d.NWAFUPassword, d.nwafuTOTPSecret(), d.Mode, d.NWAFUCaptchaYoloCmd)
		cancel()
		if err == nil {
			if result.CookieHeader == "" {
				return 0, errors.New("NWAFU login produced an empty cookie header")
			}
			d.applyNWAFULoginResult(result)
			return result.RenewalDelay, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		var loginErr *nwafuLoginError
		retryable := true
		isTOTPRejected := false
		if errors.As(err, &loginErr) {
			retryable = loginErr.Retryable
			isTOTPRejected = loginErr.Step == "totp-submit"
		}
		if !retryable || attempt == attempts {
			break
		}
		if isTOTPRejected {
			// NWAFU treats OTP values as single use. Do not resubmit the same
			// window's digits: wait for a fresh 30 second TOTP window.
			nwafuMarkTOTPWindowUsed(nwafuTOTPWindowFor(nwafuNow()))
			log.Warnf("wps: NWAFU login attempt %d/%d failed: %v; waiting for a fresh TOTP window", attempt, attempts, err)
			if err := nwafuWaitNextTOTPWindow(ctx); err != nil {
				return 0, err
			}
			continue
		}
		log.Warnf("wps: NWAFU login attempt %d/%d failed: %v; retrying in %s", attempt, attempts, err, delay)
		if err := nwafuSleep(ctx, delay); err != nil {
			return 0, err
		}
		delay *= 2
		if delay > nwafuLoginMaxRetryDelay {
			delay = nwafuLoginMaxRetryDelay
		}
	}
	if lastErr == nil {
		lastErr = errors.New("unknown error")
	}
	return 0, fmt.Errorf("NWAFU login failed after %d attempt(s): %w", tried, lastErr)
}

func (d *Wps) applyNWAFULoginResult(result *nwafuLoginResult) {
	d.cookieMu.Lock()
	d.Cookie = result.CookieHeader
	saveWpsDriverStorage(d)
	d.cookieMu.Unlock()
	missing := make([]string, 0, 3)
	for _, name := range []string{"wps_sid", "kso_sid", "rtk", "rtk_p", "itk"} {
		if result.CookieValues[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		log.Warnf("wps: NWAFU login succeeded but some expected WPS cookies are absent: %s", strings.Join(missing, ","))
	}
	log.Infof("wps: NWAFU login succeeded, captured %d WPS cookies (%s); next renewal in %s", len(result.CookieNames), strings.Join(result.CookieNames, ","), result.RenewalDelay)
}

// sortedKeys is a tiny helper for deterministic messages/tests.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
