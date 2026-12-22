package wps

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/op"
	cookiepkg "github.com/OpenListTeam/OpenList/v4/pkg/cookie"
	log "github.com/sirupsen/logrus"
)

const (
	wpsAccountWPSBaseURL = "https://account.wps.cn"
	wpsGrantTokenPath    = "/passport/secure/api/grant_token"

	// The native account SDK treats the exp/nexp cookie values as TTL
	// seconds. It schedules the next update at lastRefreshDateTime+nearExpire
	// (from nexp), never sooner than 30 seconds after a refresh.
	// Used only when a successful response carries no valid TTL value.
	wpsDefaultRenewalDelay = 9 * time.Hour
	// Native retries a failed auth-info request after 30 seconds. Later
	// failures back off further to avoid hammering the account service.
	wpsRenewalInitialRetryDelay = 30 * time.Second
	wpsRenewalMaxRetryDelay     = 15 * time.Minute
	wpsGrantTypeRefreshToken    = "refresh_token"
)

var saveWpsDriverStorage = op.MustSaveDriverStorage
var wpsMinimumRenewalDelay = 30 * time.Second

// The native client gives timer-driven auth-info renewal 15 seconds.
var wpsRenewalRequestTimeout = 15 * time.Second

func (d *Wps) accountURL(path string) string {
	// The native account SDK refreshes against account.wps.cn for both
	// personal and company sessions. A fresh password-login session carrying
	// wps.cn cookies is rejected by account.kdocs.cn with TokenInvalid
	// ("authorization unsupported"), while account.wps.cn rotates its cookies.
	return wpsAccountWPSBaseURL + path
}

// refreshSession uses the same refresh_token grant as the WPS account SDK.
// The session credentials are carried by the Cookie header; the response
// rotates Set-Cookie values (currently exp/nexp, and potentially wps_sid,
// kso_sid or csrf) which must replace the corresponding configured cookies.
// It returns the delay until the next renewal should be attempted.
func (d *Wps) refreshSession(ctx context.Context) (time.Duration, error) {
	renewCtx, cancel := context.WithTimeout(ctx, wpsRenewalRequestTimeout)
	defer cancel()
	var result apiResult
	resp, err := d.jsonRequest(renewCtx).
		SetBody(map[string]string{"grant_type": wpsGrantTypeRefreshToken}).
		SetResult(&result).
		SetError(&result).
		Post(d.accountURL(wpsGrantTokenPath))
	if err != nil {
		return 0, err
	}
	if err := checkAPI(resp, result); err != nil {
		return 0, fmt.Errorf("refresh WPS session: %w", err)
	}
	if result.Result != "ok" {
		return 0, fmt.Errorf("refresh WPS session: unexpected result %q", result.Result)
	}
	responseCookies := resp.Cookies()
	if len(responseCookies) == 0 {
		return 0, fmt.Errorf("refresh WPS session: response did not update any cookies")
	}

	changed := d.applyResponseCookies(responseCookies)
	delay := renewalDelay(responseCookies)
	if changed {
		log.Infof("wps: renewed session and updated in-memory cookies; storage persistence requested, next renewal in %s", delay)
	}
	return delay, nil
}

func (d *Wps) applyResponseCookies(responseCookies []*http.Cookie) bool {
	d.cookieMu.Lock()
	defer d.cookieMu.Unlock()

	updated, changed := mergeResponseCookies(d.Cookie, responseCookies)
	if !changed {
		return false
	}
	d.Cookie = updated
	// Persist immediately: renewed cookies may be rotated and the previous
	// values may no longer be sufficient after a restart.
	saveWpsDriverStorage(d)
	return true
}

// mergeResponseCookies applies Set-Cookie values to a Cookie request header.
// Expired/deleted cookies are removed; new and rotated cookies replace their
// previous values while preserving the existing header order.
func mergeResponseCookies(existing string, responseCookies []*http.Cookie) (string, bool) {
	cookies := cookiepkg.Parse(existing)
	changed := false
	for _, responseCookie := range responseCookies {
		if responseCookie == nil || responseCookie.Name == "" {
			continue
		}
		index := -1
		for i, cookie := range cookies {
			if cookie.Name == responseCookie.Name {
				index = i
				break
			}
		}
		if responseCookie.MaxAge < 0 || (responseCookie.Value == "" && responseCookie.MaxAge == 0) {
			if index >= 0 {
				cookies = append(cookies[:index], cookies[index+1:]...)
				changed = true
			}
			continue
		}
		if index >= 0 {
			if cookies[index].Value != responseCookie.Value {
				cookies[index].Value = responseCookie.Value
				changed = true
			}
			continue
		}
		cookies = append(cookies, &http.Cookie{Name: responseCookie.Name, Value: responseCookie.Value})
		changed = true
	}
	if !changed {
		return existing, false
	}
	return cookiepkg.ToString(cookies), true
}

// renewalDelay mirrors the native account SDK's AuthInfo update: exp/nexp
// values are TTL seconds, nexp is the "near expiry" interval and the next
// refresh is scheduled one TTL from the refresh response, with a 30 second
// lower bound. If nexp is missing or invalid, exp is used as a fallback.
func renewalDelay(responseCookies []*http.Cookie) time.Duration {
	ttlSeconds := cookieTTLSeconds(responseCookies, "nexp")
	if ttlSeconds == 0 {
		ttlSeconds = cookieTTLSeconds(responseCookies, "exp")
	}
	if ttlSeconds == 0 {
		return wpsDefaultRenewalDelay
	}
	// Convert without overflowing time.Duration on malformed input.
	if ttlSeconds > uint64((1<<63-1)/int64(time.Second)) {
		return wpsDefaultRenewalDelay
	}
	delay := time.Duration(ttlSeconds) * time.Second
	if delay < wpsMinimumRenewalDelay {
		return wpsMinimumRenewalDelay
	}
	return delay
}

func cookieTTLSeconds(responseCookies []*http.Cookie, name string) uint64 {
	for _, cookie := range responseCookies {
		if cookie == nil || cookie.Name != name {
			continue
		}
		value := strings.TrimSpace(cookie.Value)
		if value == "" {
			return 0
		}
		seconds, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return 0
		}
		return seconds
	}
	return 0
}

func nextRenewalRetryDelay(current time.Duration) time.Duration {
	if current <= 0 {
		return wpsRenewalInitialRetryDelay
	}
	next := current * 2
	if next > wpsRenewalMaxRetryDelay {
		next = wpsRenewalMaxRetryDelay
	}
	return next
}

func (d *Wps) startRenewal(delay time.Duration) {
	d.stopRenewal()
	if delay <= 0 {
		delay = wpsDefaultRenewalDelay
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	d.renewMu.Lock()
	d.renewCancel = cancel
	d.renewDone = done
	d.renewMu.Unlock()
	go d.renewalLoop(ctx, done, delay)
}

func (d *Wps) renewalLoop(ctx context.Context, done chan struct{}, delay time.Duration) {
	defer close(done)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	retryDelay := wpsRenewalInitialRetryDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		beforeRenewalCookie := d.cookieHeader()
		nextDelay, err := d.refreshSession(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if d.hasWPSNativeCredentials() {
				// The grant_token refresh failed (or the session is invalid).
				// Native email/password credential mode recovers by running the
				// helper once and replaying the full login.
				log.Warnf("wps: failed to renew session: %v; attempting full WPS email/password re-login", err)
				loginDelay, loginErr := d.wpsEmailRelogin(ctx, beforeRenewalCookie)
				if ctx.Err() != nil {
					return
				}
				if loginErr == nil {
					log.Infof("wps: WPS email/password re-login after renewal failure succeeded; next renewal in %s", loginDelay)
					retryDelay = wpsRenewalInitialRetryDelay
					timer.Reset(loginDelay)
					continue
				}
				log.Warnf("wps: WPS email/password re-login failed: %v; retrying in %s", loginErr, retryDelay)
			} else if d.hasNWAFUCredentials() {
				// The grant_token refresh failed (or the session is invalid).
				// Credential mode recovers by replaying the complete NWAFU SSO
				// login instead of only retrying the refresh request.
				log.Warnf("wps: failed to renew session: %v; attempting full NWAFU re-login", err)
				loginDelay, loginErr := d.nwafuLogin(ctx)
				if ctx.Err() != nil {
					return
				}
				if loginErr == nil {
					log.Infof("wps: NWAFU re-login after renewal failure succeeded; next renewal in %s", loginDelay)
					retryDelay = wpsRenewalInitialRetryDelay
					timer.Reset(loginDelay)
					continue
				}
				log.Warnf("wps: NWAFU re-login failed: %v; retrying in %s", loginErr, retryDelay)
			} else {
				log.Warnf("wps: failed to renew session: %v; retrying in %s", err, retryDelay)
			}
			nextDelay = retryDelay
			retryDelay = nextRenewalRetryDelay(retryDelay)
		} else {
			retryDelay = wpsRenewalInitialRetryDelay
		}
		timer.Reset(nextDelay)
	}
}

func (d *Wps) stopRenewal() {
	d.renewMu.Lock()
	cancel := d.renewCancel
	done := d.renewDone
	d.renewCancel = nil
	d.renewDone = nil
	d.renewMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}
