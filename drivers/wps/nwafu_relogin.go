package wps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"
)

// nwafuReloginAttemptKey marks a resty request that has already triggered one
// automatic NWAFU re-login, so a retried request cannot loop on login.
type nwafuReloginAttemptKey struct{}

var wpsAuthExpiredResults = map[string]struct{}{
	"usernotlogin":      {},
	"notlogin":          {},
	"needlogin":         {},
	"loginrequired":     {},
	"tokeninvalid":      {},
	"invalidtoken":      {},
	"tokenexpired":      {},
	"invalidwpssid":     {},
	"poptokeninvalid":   {},
	"sessionidnotexist": {},
	"invalidgrant":      {},
	"invalidsessionid":  {},
	"invalidsession":    {},
	"sessionexpired":    {},
	"sessioninvalid":    {},
	"authorizationfail": {},
}

// wpsResponseAuthExpired reports whether a WPS API response means the current
// session is no longer authenticated. Plain 403 permission errors with other
// business result codes are not treated as session expiry.
func wpsResponseAuthExpired(resp *resty.Response) bool {
	if resp == nil {
		return false
	}
	status := resp.StatusCode()
	body := resp.String()
	if status == http.StatusUnauthorized {
		return true
	}
	var result apiResult
	if json.Unmarshal([]byte(body), &result) == nil && result.Result != "" {
		if _, ok := wpsAuthExpiredResults[strings.ToLower(result.Result)]; ok {
			return true
		}
		if status == http.StatusForbidden {
			msg := strings.ToLower(result.Msg)
			for _, marker := range []string{"login again", "not login", "session expired", "token invalid", "token expired", "invalid token", "unauthorized"} {
				if strings.Contains(msg, marker) {
					return true
				}
			}
		}
		return false
	}
	return false
}

// enableNWAFUAutoRelogin is kept for callers/tests that used the original
// NWAFU-only name. It now enables automatic re-login for either credential
// mode (native WPS email/password or NWAFU SSO).
func (d *Wps) enableNWAFUAutoRelogin() {
	d.enableAutoRelogin()
}

// enableAutoRelogin installs a resty retry condition for credential mode:
// when a runtime API call reports an expired/invalid WPS session, the slice
// runs one full credential login (native WPS email/password when configured,
// otherwise NWAFU SSO), replaces the cookie, and retries the request with the
// new session. The islogin and grant_token endpoints are handled explicitly by
// Init and the renewal loop, so they are skipped here.
func (d *Wps) enableAutoRelogin() {
	if d.client == nil || (!d.hasNWAFUCredentials() && !d.hasWPSNativeCredentials()) {
		return
	}
	d.client.SetRetryCount(nwafuWPSAuthRetryCount)
	d.client.SetRetryWaitTime(nwafuWPSAuthRetryWaitTime)
	d.client.SetRetryMaxWaitTime(nwafuWPSAuthRetryWaitTime)
	d.client.AddRetryCondition(d.wpsAuthRetryCondition)
	d.client.OnBeforeRequest(func(_ *resty.Client, r *resty.Request) error {
		// The Cookie header is resolved again for every attempt, including a
		// retry that follows a successful credential re-login.
		r.SetHeader("Cookie", d.cookieHeader())
		return nil
	})
}

// nwafuAuthRetryCondition is kept as an alias for the generic condition.
func (d *Wps) nwafuAuthRetryCondition(resp *resty.Response, err error) bool {
	return d.wpsAuthRetryCondition(resp, err)
}

func (d *Wps) wpsAuthRetryCondition(resp *resty.Response, err error) bool {
	if err != nil || resp == nil || (!d.hasNWAFUCredentials() && !d.hasWPSNativeCredentials()) {
		return false
	}
	req := resp.Request
	if req == nil {
		return false
	}
	path := nwafuRestyRequestPath(req)
	switch path {
	case wpsGrantTokenPath, "/api/v3/islogin":
		return false
	}
	if !wpsResponseAuthExpired(resp) {
		return false
	}
	ctx := req.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Value(nwafuReloginAttemptKey{}) != nil {
		return false
	}
	req.SetContext(context.WithValue(ctx, nwafuReloginAttemptKey{}, true))

	loginCtx := ctx
	cancel := func() {}
	if nwafuLoginAttemptTimeout > 0 {
		loginCtx, cancel = context.WithTimeout(ctx, nwafuLoginAttemptTimeout)
	}
	defer cancel()
	// The cookie that produced the failed response is the stale value. Passing
	// it lets wpsEmailRelogin skip a duplicate browser login if another
	// goroutine already replaced the session while this request was in flight.
	staleCookie := ""
	if req.Header != nil {
		staleCookie = req.Header.Get("Cookie")
	}
	var loginErr error
	if d.hasWPSNativeCredentials() {
		_, loginErr = d.wpsEmailRelogin(loginCtx, staleCookie)
	} else {
		_, loginErr = d.nwafuLogin(loginCtx)
	}
	if loginErr != nil {
		log.Warnf("wps: automatic %s re-login after expired WPS session failed: %v", d.wpsLoginDisplayMethod(), loginErr)
		return false
	}
	log.Infof("wps: detected expired WPS session (HTTP %d), %s re-login succeeded; retrying %s %s", resp.StatusCode(), d.wpsLoginDisplayMethod(), req.Method, path)
	return true
}

func nwafuRestyRequestPath(req *resty.Request) string {
	if req == nil {
		return ""
	}
	u, err := url.Parse(req.URL)
	if err != nil {
		return ""
	}
	return u.Path
}
