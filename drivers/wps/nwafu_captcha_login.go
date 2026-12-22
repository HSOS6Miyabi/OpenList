package wps

// Integration of the pure-Go NWAFU CAS slider captcha solver into the direct
// login/relogin flow. No external CLI, browser, OCR model or credential is
// needed: the solver is compiled into OpenList and runs in-process.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
)

const (
	nwafuCaptchaSliderEnv      = "NWAFU_CAPTCHA_SLIDER"
	nwafuCaptchaForceEnv       = "NWAFU_CAPTCHA_FORCE"
	nwafuCaptchaTraceEnv       = "NWAFU_CAPTCHA_TRACE"
	nwafuCaptchaMaxAttemptsEnv = "NWAFU_CAPTCHA_MAX_ATTEMPTS"

	nwafuCaptchaDefaultMaxAttempts = 3
	nwafuCaptchaMaxAttemptsLimit   = 10
)

// nwafuCaptchaSleep waits out the generated drag duration before posting the
// slider signature. It is a package variable so tests can record/accelerate
// the wait without changing the track generator.
var nwafuCaptchaSleep = nwafuSleep

// nwafuCaptchaConfig controls automatic slider solving. Environment variables
// are read per login attempt so operators and tests can change behavior without
// rebuilding:
//
//	NWAFU_CAPTCHA_SLIDER=off|0|false|no|disabled  disable automatic solving (default on)
//	NWAFU_CAPTCHA_FORCE=1                         solve a slider even if checkNeedCaptcha says false
//	NWAFU_CAPTCHA_TRACE=1                         log hole/track/verify metadata (never credentials)
//	NWAFU_CAPTCHA_MAX_ATTEMPTS=1..10              fresh challenges / password retries per login (default 3; also bounds image-captcha refresh retries)
type nwafuCaptchaConfig struct {
	SolveSlider bool
	MaxAttempts int
	Force       bool
	Trace       bool
}

func nwafuEnvFlag(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func nwafuCaptchaConfigFromEnv() nwafuCaptchaConfig {
	cfg := nwafuCaptchaConfig{
		SolveSlider: true,
		MaxAttempts: nwafuCaptchaDefaultMaxAttempts,
		Force:       nwafuEnvFlag(nwafuCaptchaForceEnv),
		Trace:       nwafuEnvFlag(nwafuCaptchaTraceEnv),
	}
	if raw, ok := os.LookupEnv(nwafuCaptchaSliderEnv); ok {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "off", "0", "false", "no", "disabled":
			cfg.SolveSlider = false
		}
	}
	if raw := strings.TrimSpace(os.Getenv(nwafuCaptchaMaxAttemptsEnv)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n < 1 {
				n = 1
			}
			if n > nwafuCaptchaMaxAttemptsLimit {
				n = nwafuCaptchaMaxAttemptsLimit
			}
			cfg.MaxAttempts = n
		}
	}
	if cfg.MaxAttempts < 1 {
		cfg.MaxAttempts = nwafuCaptchaDefaultMaxAttempts
	}
	return cfg
}

func nwafuCaptchaTracef(cfg nwafuCaptchaConfig, format string, args ...interface{}) {
	if cfg.Trace {
		log.Infof("nwafu-captcha: "+format, args...)
	}
}

// nwafuCheckNeedCaptcha asks CAS whether the next password submission needs a
// captcha. It is a best-effort hint: callers treat an error as "not known to
// need a captcha" and let the password POST response decide.
func nwafuCheckNeedCaptcha(ctx context.Context, sess *nwafuSession, authBase, username, referer string) (bool, error) {
	q := url.Values{}
	q.Set("username", strings.TrimSpace(username))
	q.Set("_", strconv.FormatInt(nwafuNow().UnixMilli(), 10))
	checkURL := authBase + "/authserver/checkNeedCaptcha.htl?" + q.Encode()
	resp, err := sess.do(ctx, http.MethodGet, checkURL, nwafuRequestOptions{headers: map[string]string{
		"Referer":          referer,
		"X-Requested-With": "XMLHttpRequest",
		"Accept":           "application/json, text/javascript, */*; q=0.01",
	}})
	if err != nil {
		return false, fmt.Errorf("NWAFU checkNeedCaptcha request: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("NWAFU checkNeedCaptcha failed (HTTP %d)", resp.StatusCode)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &raw); err != nil {
		return false, fmt.Errorf("decode NWAFU checkNeedCaptcha response (HTTP %d): %w", resp.StatusCode, err)
	}
	for _, key := range []string{"isNeed", "isNeeded"} {
		if value, ok := raw[key]; ok {
			var needed bool
			if err := json.Unmarshal(value, &needed); err != nil {
				return false, fmt.Errorf("decode NWAFU checkNeedCaptcha %s: %w", key, err)
			}
			return needed, nil
		}
	}
	return false, nil
}

// nwafuShouldRetryPasswordWithCaptcha decides whether a rejected password POST
// should be retried on the refreshed form (which carries a rotated execution
// token and pwdEncryptSalt) after a forced slider solve.
//
//   - A captcha-worded error always retries.
//   - When checkNeedCaptcha itself failed, ambiguous non-credential errors also
//     retry, covering servers that phrase the captcha requirement differently
//     or return a generic error page.
//   - A clear wrong-username/password error never retries, to conserve the
//     account's bad-credential budget.
func nwafuShouldRetryPasswordWithCaptcha(attempt, maxAttempts int, refreshedForm, precheckFailed bool, casError string) bool {
	if !refreshedForm || attempt >= maxAttempts {
		return false
	}
	lower := strings.ToLower(casError)
	captchaProblem := strings.Contains(casError, "验证码") || strings.Contains(casError, "动态码") ||
		strings.Contains(casError, "滑块") || strings.Contains(lower, "captcha")
	wrongCredentials := strings.Contains(casError, "用户名或者密码有误") ||
		strings.Contains(casError, "用户名或密码有误") ||
		strings.Contains(casError, "用户名或密码不正确") ||
		strings.Contains(casError, "用户名或密码错误") ||
		strings.Contains(casError, "用户名不存在") ||
		strings.Contains(casError, "密码不正确") ||
		strings.Contains(casError, "密码有误") ||
		strings.Contains(casError, "密码错误")
	return captchaProblem || (precheckFailed && !wrongCredentials)
}

func nwafuSliderJSONInt(raw json.RawMessage) (int, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	s = strings.Trim(s, `"`)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	return int(f), true
}

// nwafuSolveSliderCaptcha fetches fresh slider challenges until one is
// accepted or cfg.MaxAttempts is exhausted. Every attempt is a brand-new
// toSliderCaptcha -> openSliderCaptcha -> solve -> wait -> verify round on the
// same CAS session. Failures are bounded; an exhausted solve is non-retryable
// so the outer login loop does not multiply the challenge budget.
func nwafuSolveSliderCaptcha(ctx context.Context, sess *nwafuSession, authBase string, cfg nwafuCaptchaConfig, referer string) error {
	attempts := cfg.MaxAttempts
	if attempts < 1 {
		attempts = nwafuCaptchaDefaultMaxAttempts
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := nwafuVerifySliderOnce(ctx, sess, authBase, cfg, referer)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = err
		nwafuCaptchaTracef(cfg, "slider captcha attempt %d/%d failed: %v", attempt, attempts, err)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("unknown error")
	}
	return nwafuErrorf("cas-captcha", false, "NWAFU CAS slider captcha failed after %d attempt(s): %v", attempts, lastErr)
}

func nwafuVerifySliderOnce(ctx context.Context, sess *nwafuSession, authBase string, cfg nwafuCaptchaConfig, referer string) error {
	xhrAccept := "application/json, text/javascript, */*; q=0.01"
	toSliderURL := authBase + "/authserver/common/toSliderCaptcha.htl"
	initResp, err := sess.do(ctx, http.MethodGet, toSliderURL, nwafuRequestOptions{headers: map[string]string{
		"Referer":          referer,
		"X-Requested-With": "XMLHttpRequest",
		"Accept":           xhrAccept,
	}})
	if err != nil {
		return fmt.Errorf("fetch NWAFU CAS slider page: %w", err)
	}
	if (initResp.StatusCode < 200 || initResp.StatusCode >= 300) || !strings.Contains(string(initResp.Body), "sliderDiv") {
		return fmt.Errorf("NWAFU CAS slider page was unavailable (HTTP %d)", initResp.StatusCode)
	}

	openResp, err := sess.do(ctx, http.MethodGet, authBase+"/authserver/common/openSliderCaptcha.htl", nwafuRequestOptions{headers: map[string]string{
		"Referer":          toSliderURL,
		"X-Requested-With": "XMLHttpRequest",
		"Accept":           xhrAccept,
	}})
	if err != nil {
		return fmt.Errorf("fetch NWAFU CAS slider challenge: %w", err)
	}
	if openResp.StatusCode < 200 || openResp.StatusCode >= 300 {
		return fmt.Errorf("NWAFU CAS openSliderCaptcha failed (HTTP %d): %s", openResp.StatusCode, nwafuBodySnippet(openResp.Body))
	}
	var challenge nwafuSliderChallenge
	if err := json.Unmarshal(openResp.Body, &challenge); err != nil {
		return fmt.Errorf("decode NWAFU CAS slider challenge (HTTP %d): %w", openResp.StatusCode, err)
	}
	solution, err := nwafuSolveSliderChallenge(&challenge)
	if err != nil {
		return fmt.Errorf("solve NWAFU CAS slider captcha: %w", err)
	}
	// Diagnostics only: target/score/track metadata contain no credentials.
	nwafuCaptchaTracef(cfg,
		"hole x=%d y=%d score=%.1f big=%dx%d piece=%dx%d moveLength=%.3f waitMs=%d",
		solution.Target.X, solution.Target.Y, solution.Target.Score,
		solution.Target.BigWidth, solution.Target.BigHeight,
		solution.Target.PieceWidth, solution.Target.PieceHeight,
		solution.Target.MoveLength, solution.WaitMS)

	// The server expects the drag to have taken about sum(tracks[].c) ms.
	if err := nwafuCaptchaSleep(ctx, time.Duration(solution.WaitMS)*time.Millisecond); err != nil {
		return fmt.Errorf("wait slider track time: %w", err)
	}

	form := url.Values{}
	form.Set("sign", solution.Sign)
	verifyResp, err := sess.do(ctx, http.MethodPost, authBase+"/authserver/common/verifySliderCaptcha.htl", nwafuRequestOptions{
		form: form,
		headers: map[string]string{
			"Referer":          toSliderURL,
			"Origin":           authBase,
			"X-Requested-With": "XMLHttpRequest",
			"Accept":           xhrAccept,
		},
	})
	if err != nil {
		return fmt.Errorf("post NWAFU CAS slider verification: %w", err)
	}
	if verifyResp.StatusCode < 200 || verifyResp.StatusCode >= 300 {
		return fmt.Errorf("NWAFU CAS verifySliderCaptcha failed (HTTP %d): %s", verifyResp.StatusCode, nwafuBodySnippet(verifyResp.Body))
	}
	var result struct {
		ErrorCode json.RawMessage `json:"errorCode"`
		ErrorMsg  string          `json:"errorMsg"`
	}
	if err := json.Unmarshal(verifyResp.Body, &result); err != nil {
		return fmt.Errorf("decode NWAFU CAS slider verification (HTTP %d): %w", verifyResp.StatusCode, err)
	}
	code, hasCode := nwafuSliderJSONInt(result.ErrorCode)
	accepted := (hasCode && code == 1) || result.ErrorMsg == "success"
	codeText, msgText := "?", result.ErrorMsg
	if hasCode {
		codeText = strconv.Itoa(code)
	}
	if msgText == "" {
		msgText = "?"
	}
	nwafuCaptchaTracef(cfg, "verify errorCode=%s errorMsg=%s", codeText, msgText)
	if !accepted {
		return fmt.Errorf("NWAFU CAS slider captcha was rejected (errorCode=%s, errorMsg=%s)", codeText, msgText)
	}
	return nil
}
