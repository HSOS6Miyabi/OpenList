# WPS email/password login + Geetest v4 — capture-based spec

**Date:** 2026-12-22 14:35–14:44 +08 (Asia/Shanghai)
**Target:** `https://account.wps.cn/v1/accountlogin?keeponline=true&loginpageiframe=true` (native WPS email/password login; old account `neko@nwafu.edu.cn`, supplied password)
**Result:** Native login **succeeded twice** in Playwright, each time after passing Geetest v4, and `/api/v3/islogin` returned:
`{"result":"ok","userid":1662033382,"companyid":619603640,"is_company_account":true,"is_plus":true,"loginmode":"email:n***o@nwafu.edu.cn"}`.
`/api/v5/groups` also returned HTTP 200. **The old WPS email/password credentials are still valid.**

All values below are from live traffic; no raw password, TOTP secret, or cookie values are written in this document. Evidence is under `artifacts/`.

## TL;DR — feasibility

- **Password + WPS business API is ordinary HTTPS form/JSON**, not encrypted beyond one RSA step.
- **A fresh Geetest v4 challenge is unavoidable for email login** with this account/IP: after clicking 立即登录 the page loads `gt4.js`, requests `gcaptcha4.geetest.com/load`, and does not POST credentials until the slider is solved.
- **Slider offset can be solved algorithmically**: 2/2 fresh puzzles solved by simple image analysis (no YOLO required for these samples):
  - run 1: silhouette template IoU `.958` at natural translation `(dx=209, dy=20)`; dragged `210.4` CSS px → pass.
  - run 2: hidden-luminance normalized correlation `0.911` at `(dx=124, dy=111)`; dragged `124.8` CSS px → pass.
  - Both puzzles were a bright `80×80` cut-out (alpha shape) and several dark 300×200-space decoy gaps. `ypos` from `load` (`20` and `92`) plus slice alpha bbox told the vertical band; mask matching / correlation picked the right gap.
- **But fully-pure-HTTP login is blocked by GeeTest's `w`**: after dragging, the browser sends `GET gcaptcha4.geetest.com/verify?...&w=<2016-hex>&td=<720-char>&...`. `w` is generated/encrypted by the obfuscated `gcaptcha4.js` from the pointer trajectory, timing, slide answer and challenge payload. Removing `w` from a replay returns `{"status":"error","code":"-50002","msg":"param decrypt error"}`. (Removing `td` still succeeded in our replay sample, so `td` was optional there.)
- **Recommended practical automation:** use Playwright/Chrome for the Geetest widget (let page JS create `w` and `seccode`), then either let it finish or pass the resulting `seccode` to the WPS steps via HTTP. Pure HTTP would require reimplementing Geetest's `w` crypto/trajectory encoder; we did not complete that reverse-engineering in this timebox. A captured `verify` URL can be replayed and returns the same `seccode`, but an old `seccode` replayed later/new-session in `safe_verify` returned 403 `InvalidCaptcha` (freshness/binding matters).

## Captured flow (two independent successful runs)

### 1. Login page

`GET https://account.wps.cn/v1/accountlogin?keeponline=true&loginpageiframe=true` → HTTP 200 HTML (82,024 bytes).

Fields: `input#email` (`手机或邮箱`), `input#password`, `a#login`. Hidden `#agreeProtocal` exists; clicking login worked with it unchecked in this page (the standalone top-level page is the iframe content itself; no protocol dialog appeared).

Page JS checks `GET https://account.wps.cn/api/switch?key=Enabled_GeeTestCaptcha` → `{"result":"ok","status":true}`. If true it uses GeeTest (captchaId `703298677ada65c569195d173645cde7`, script `https://static.geetest.com/v4/gt4.js`, product `bind`); otherwise Aliyun v2 is the configured fallback.

### 2. Geetest v4 load (triggered by clicking 立即登录)

```
GET https://gcaptcha4.geetest.com/load
    ?callback=geetest_<ms>&captcha_id=703298677ada65c569195d173645cde7
    &challenge=<uuid4>&client_type=web&lang=zho
Referer: https://account.wps.cn/
```

Returns JSONP `geetest_<ms>({...})`, `status:"success"`, a `data` object. Observed keys (run 1):

| field | observed |
|---|---|
| `lot_number` | 32 hex chars |
| `captcha_type` | `"slide"` |
| `slice`, `bg` | relative 120/117-char paths under `https://static.geetest.com/`; `80×80` slice PNG and `300×200` bg PNG |
| `ypos` | `20` (run 2: `92`); vertical CSS/natural top where the slice is shown = the target gap's vertical band |
| `arrow` | `"arrow_1"` |
| `js`, `css`, `static_path`, `gct_path` | `/js/gcaptcha4.js`, `/css/gcaptcha4.css`, `/v4/static/v1.9.10-be7fe1`, `/v4/gct/gct4.5a2e755576738ba0499d714db4f1c9e0.js` |
| `show_voice` | `true` |
| `feedback` | `""` |
| `logo` | `false` |
| `pt`, `lt` | `"1"`, `"1"` |
| `captcha_mode` | `"adaptive"` |
| `guard` | `false` |
| `check_device` | `true` |
| `language`, `lang_reverse` | `"zho"`, `false` |
| `custom_theme` | blue `stereoscopic` theme object |
| `pow_detail` | `{version:"1", bits:0, datetime:"...", hashfunc:"md5"}` (bits=0 in both samples) |
| `payload` | ~1068-char variable string |
| `process_token` | 64 hex chars |
| `payload_protocol` | `1` |

Static code: `gt4.js`, then `gcaptcha4.js` (v1.9.10-be7fe1), locale `i18n/zho.js`, sprite, etc. Core challenge params in `w` are produced client-side after pointer interaction.

### 3. Slider drag

DOM: `.geetest_btn` start box `(525.1, 480.3, 81.0, 50.6)`; `.geetest_slice` starts at `(525.1, ypos + bgTop, 80, 80)` with `bgTop=271`; `.geetest_bg` is `302×201` CSS for natural `300×200` image. Mouse down at button center, moved in ~34 steps over ~1.1 s with small vertical wobble, release. Only one drag in each run.

Run 1: natural bg was a blue sky / white building with three dark triangle gaps. Correct gap = top-right (`bbox 220..277, 34..85`); slice alpha bbox `(11..68, 14..65)`; best unrotated binary-mask IoU `0.958` at `dx=209, dy=20`; next candidates `.636` and `.641`. Dragged `210.4` CSS px (`209 * 302/300`) → `验证通过`.

Run 2: blue ocean/iceberg with three dark puzzle-piece gaps. Slice alpha bbox `11..68, 15..64`; normalized luminance correlation of eroded alpha interior with the *darkened* bg peaked at `(dx=124, dy=111)` with `0.911`; this aligns with `ypos=92`/slice alpha. Dragged `124.8` CSS px → `验证通过`.

No YOLO/training was needed for these: threshold + connected components + template IoU, or normalized correlation on the darkened gap content, produced the answer. YOLO could be useful only to generalise gap detection over many background types if classical matching proves brittle; it cannot replace `w` generation.

### 4. Geetest verify

On release, GeeTest JS sends (observable in Chrome network):

```
GET https://gcaptcha4.geetest.com/verify
  ?callback=geetest_<ms>
  &captcha_id=703298677ada65c569195d173645cde7
  &client_type=web
  &lot_number=<32hex from load>
  &payload=<~1068 char payload from load>
  &process_token=<64hex from load>
  &payload_protocol=1&pt=1
  &w=<2016 ASCII hex chars (~1008 bytes)>
  &td=<~720-char base64 gzip string>
```

`w` is a single encrypted blob (not simple URL encoding of x/y). Our replay results:

| replay | result |
|---|---|
| exact captured URL | HTTP 200 `status:"success"` (same `seccode` again) |
| remove `w` | HTTP 200 `{"status":"error","code":"-50002","msg":"param decrypt error","desc":{"type":"defined error"}}` |
| remove `td` | HTTP 200 success, same `seccode` |

Verify success JSONP:

```json
{"status":"success","data":{
  "lot_number":"<lot>",
  "result":"success",
  "fail_count":0,
  "seccode":{
    "captcha_id":"703298677ada65c569195d173645cde7",
    "lot_number":"<lot>",
    "pass_token":"<64 hex>",
    "gen_time":"<10-digit epoch seconds>",
    "captcha_output":"<~512 url-safe chars>"
  },
  "score":"14",
  "payload":"<~1132 chars>",
  "process_token":"<64 hex>",
  "payload_protocol":1
}}
```

The WPS front-end consumes `lot_number`, `captcha_output`, `pass_token`, `gen_time` from `seccode` and packs them into `captcha_params` (JSON string) for the next request.

### 5. WPS passkey / RSA password encryption

After GeeTest success, the login JS calls `common.encryptPassword($("#password").val(), {account: $("#email").val()})`:

```
GET https://account.wps.cn/api/v3/passkey?account=<urlencoded email>&_=<ms>
Referer: https://account.wps.cn/v1/accountlogin?keeponline=true&loginpageiframe=true
```

→ HTTP 200:

```json
{"pass_key":"<base64 DER RSA public key>","result":"ok","ssid":"<32-char session ID>"}
```

`pass_key` is a **256-bit RSA public key** (`key_size=256`, base64 DER length 84). The page uses `JSEncrypt().setPublicKey(pass_key); password = encrypt(clearPassword)` — i.e. **RSAES-PKCS1-v1_5**, then standard Base64. Ciphertext is 44 Base64 chars for the supplied 16-char password. (PKCS#1 v1.5 bound for 256-bit key: ≤21 UTF-8 bytes password.) `ssid` from this response is used below; it is not a Geetest value.

We also confirmed a 44-char RSA ciphertext can be produced independently with `cryptography` using the returned DER key. (Note: JSEncrypt has a 256-bit key quirk; use RSA/NONE/PKCS1v15 padding, not OAEP.)

### 6. Credential validation endpoint

```
POST https://account.wps.cn/api/v3/account/safe_verify
Content-Type: application/x-www-form-urlencoded
Referer: https://account.wps.cn/v1/accountlogin?keeponline=true&loginpageiframe=true
Origin: https://account.wps.cn
X-CSRFToken: <32-char csrf value; same as cookie csrf>
```

Form fields observed (order irrelevant):

| field | value |
|---|---|
| `ssid` | ssid from `/api/v3/passkey` |
| `password` | Base64 RSA-encrypt(clear password, `pass_key`), 44 chars |
| `account` | email |
| `from` | `v1/accountlogin` |
| `source` | `web` |
| `keeponline` | `1` (checkbox `#keepOnline` is checked by default) |
| `captcha_type` | `geetest` |
| `captcha_params` | JSON string with exactly `lot_number`, `captcha_output`, `pass_token`, `gen_time` from verify `seccode`; example 685 chars |

CSRF: `common.getCsrftoken()` returns existing cookie `csrf` or generates 32 chars from `ABCDEFGHJKMNPQRSTWXYZabcdefhijkmnprstwxyz2345678` and sets it on `.wps.cn`; for pure HTTP set `csrf` cookie yourself and send `X-CSRFToken`. The accountlogin GET itself did not set `csrf`.

Success: HTTP 200, `content-length: 57`, JSON `{"result":"ok","ssid":"<same 32-char ssid>"}` is the exact 57-byte shape (the page navigated immediately, so CDP `getResponseBody` missed it; the length was recorded and matches this JSON exactly; client JS then uses `o.result` and `o.ssid`).
Failure example from reusing an expired token in a fresh HTTP session: HTTP 403 `{"result":"InvalidCaptcha","msg":"无效的验证码"}`. This endpoint is where **email/password correctness is checked**; correct credentials + fresh captcha gave success twice. We did not see an invalid-password response in these runs.

After success the page JS navigates to:

```
GET /v1/verifycallbackapp?keeponline=true&loginpageiframe=true&verifyresult=ok&logintype=v1%2Faccountlogin&ssid=<ssid>&account=<urlencoded email>
→ 200 HTML (30,347 bytes in captured HTML response)
GET /v1/chooseaccount?keeponline=true&loginpageiframe=true&verifyresult=ok&logintype=v1%2Faccountlogin&ssid=<ssid>&account=<urlencoded email>
→ 200 HTML (116,722 bytes)
```

### 7. Final session issuance

The choose-account page calls:

```
GET https://account.wps.cn/api/v3/login/users?ssid=<ssid>&filter_rule=normal&check_rule=second_phone&_=<ms>
```

→ HTTP 200 `result:"ok"`, single user:
`userid 1662033382`, `nickname 王美丽`, `company_id 619603640`, `is_company_account:true`, `status:1`, `need_tfa:false`, `default_select:true`. (`auth_type:"email"`; same WPS userid as the NWAFU SSO login.)

Then, for this email flow the browser sent (JSON):

```
POST https://account.wps.cn/passport/secure/api/login
Content-Type: application/json
X-CSRFToken: <csrf>
Referer: https://account.wps.cn/v1/chooseaccount?...&ssid=<ssid>&account=<email>
Origin: https://account.wps.cn
```

```json
{
  "user_ids": [1662033382],
  "ssid": "<ssid>",
  "page": "v1/accountlogin",
  "append_only": false,
  "slv": "ecdsa_itk",
  "public_key": "<JWK JSON string from ksoAccount.getJwkPublicKeyStr()>",
  "ssid_sign": "<base64url signature from ksoAccount.signLoginData(ssid)>"
}
```

Note: `from` is omitted because it is undefined in the login-page flow. In the NWAFU SSO flow, the same endpoint accepted `{"user_ids":[1662033382],"ssid":"<ssid>","from":"","page":"applogin","append_only":false,"slv":"none"}`. We did not independently test `slv:"none"` on an email-flow session before its `ssid` was consumed; if signature reproduction is hard, try `slv:"none"` first (accepted for the same account in SSO).

Response HTTP 200:

```json
{"result":"ok","data":{"callback":"","is_company_account":true,"changepwd":false,
 "jwk":"<server JWK>","appended_users":[1662033382]}}
```

Then `GET https://account.wps.cn/loginCallbackApp?keeponline=true&loginpageiframe=true&logintype=v1%2Faccountlogin&account=neko%40nwafu.edu.cn` → 200 (44,105 bytes), and the page lands on `/usercenter/apps?isclient=false`.

**Final cookie jar (16 `.wps.cn` cookies):**
`rtk, rtk_p, itk, csrf, _ku, cid, coa_id, cv, exp, kso_sid, nexp, uid, wps_sid, lang, arrowMore, plusua`
Raw cookie header (1,605 bytes at capture time) saved to `artifacts/verified_email_session_cookie.txt`; `artifacts/verified_islogin.json` recorded HTTP 200 `result:ok`, `userid=1662033382`, `companyid=619603640`, `loginmode=email:n***o@nwafu.edu.cn`, `loginmode` masked. (`wpsqing_autoLoginV1`/`ks_local_token`/`cookieCheck` were absent in this fresh direct login; all critical tokens incl. `rtk`,`rtk_p`,`itk`,`wps_sid`,`kso_sid` were present.)

Cookie issuance was not readable from CDP `response.headers` (no Set-Cookie listed); use the browser cookie jar after reaching `/usercenter` (or intercept `Set-Cookie` via CDP `Network.getAllCookies`/a proxy). We did not implement the remaining steps after `safe_verify` in pure HTTP for this email flow; the SSO-flow spec (`../nwafu-login-spec/spec.md`) documents the same final `login/users` → `passport/secure/api/login` endpoints with `slv:none` verified pure HTTP.

## `w` reverse-engineering status (not completed)

- Captured `w`: 2016 ASCII hex chars (~1008 bytes). `td`: 720 chars, starts `H4sI...` → base64(gzip(...)) likely pointer telemetry JSON; not needed for the replay we tried.
- GeeTest docs/reverse-engineering articles describe v4 `w` as an encrypted blob combining slide track (`[[x,y,t],...]`), total slide time, slide distance/user response, device ID, PoW message/sign etc. with AES/RSA layers. We did not recover the exact keys/format for v1.9.10-be7fe1.
- Practical options:
  1. **Minimal browser automation (recommended):** Playwright/Chrome; solves in this workspace (`run2_prep.mjs` → solve with `solve_and_trace2.mjs`/`solve_and_trace.mjs`).
  2. **Hybrid:** Playwright only to load GeeTest, drag and capture the `load`/`verify` response; then submit `safe_verify` + rest via HTTP. Would need the `safe_verify` response cookies/Set-Cookie handling, which we did not finish in pure HTTP.
  3. **Pure HTTP / Node:** extract `gcaptcha4.js` and reimplement `w` generation (harder, obfuscated; or drive it via a DOM/JS engine). Then `load → solve offset → build track → AES/RSA `w` → verify → safe_verify` can all be plain HTTPS. This is a reverse-engineering project, not a turnkey endpoint.

Replay observations: fixed verify URL returned success repeatedly and identical `seccode` within a short period; but re-using its `captcha_params` in a fresh WPS session later gave `InvalidCaptcha`. So a captured `w`/seccode can be replayed for a while but is not a permanent bypass; fresh logins need fresh challenges.

## Artifacts

- `artifacts/network_trace.json` — pre/post-captcha navigate, load, initial switch; includes Geetest `load` JSON.
- `artifacts/post_captcha_trace.json` — first run after solve: verify URL/JSON, `/api/v3/passkey`, `safe_verify` request, `/api/v3/login/users`, `passport/secure/api/login` with `ecdsa_itk`, cookies etc. Password field redacted in the saved trace.
- `artifacts/post_captcha_trace2.json` — second run with CDP traces, full verify JSON, second captcha run, safe_verify request, login calls, response bodies where readable.
- `artifacts/accountlogin_raw.html` — raw login page HTML (includes `accountSmartCaptcha` config: captchaId, product bind, GeeTest fallback).
- `artifacts/captcha_bg.png`, `artifacts/captcha_slice.png` — run 1 images (triangles); `run2_bg.png`, `run2_slice.png` — run 2 images (ocean/iceberg).
- `artifacts/verified_email_session_cookie.txt`, `verified_islogin.json`, `verified_groups.json`.
- `trace_login.mjs` — Playwright/CDP harness: opens login page, fills credentials, clicks login, saves captcha images + pre-captcha trace.
- `solve_and_trace.mjs` / `solve_and_trace2.mjs` — Playwright/CDP harness: drags `.geetest_btn` by given px, traces and captures post-captcha requests; both drag values (`210.4`, `124.8`) were tested live and passed.
- `solve` notes: `analyze_captcha.py`, `match_shapes.py`, `run2_corr.py`, `test_geetest_replay.py`, `test_safe_verify_replay.py`.

## Bottom line

- **Email/password correctness:** verified; old credentials work (2/2 successful fresh sessions). Login returns `result:ok`, `loginmode:email:n***o@nwafu.edu.cn`, userid 1662033382, companyid 619603640. Groups API works.
- **Pure HTTP without any JS:** not turnkey because GeeTest `w` is required and generated by obfuscated JS; slider offset itself is solvable by CV. Best production path is minimal Playwright automation, or a hybrid where Playwright solves GeeTest and HTTP handles the WPS JSON steps. YOLO is optional for image localization; the bigger blocker is `w`, not gap detection.
