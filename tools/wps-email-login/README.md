# WPS native email/password login helper

This directory contains the distributable helper used by the OpenList WPS
driver (`drivers/wps`) for **native WPS account email/password login**
(`account.wps.cn/v1/accountlogin`). It is an alternative to the pure-Go NWAFU
SSO login: it signs in with the WPS account email and password instead of the
campus account, and WPS may present a Geetest v4 slide captcha for it.

WPS generates the Geetest `w` token with the login page's own JavaScript, so
this helper drives the installed Chrome/Edge through `playwright-core`, reads
the captcha images from the page canvas, solves the slide locally with a small
pure-JavaScript CV routine and performs the drag. Everything after the helper
returns the session cookie is ordinary HTTPS handled by the OpenList driver:
`islogin` verification, `grant_token` renewal, persistence and automatic
re-login.

## Requirements

- **Node.js >= 20** (`node` in `PATH`, or set `WPS_NODE` to the executable).
- **Google Chrome or Microsoft Edge** installed in its standard location
  (or set `WPS_BROWSER_PATH`).
- No Python, Pillow, numpy, Playwright browser download or cloud API is
  required. `node_modules/playwright-core` is included; the helper launches
  the system browser.

## Usage

```powershell
$env:WPS_EMAIL = '<wps account email>'
$env:WPS_PASSWORD = '<wps account password>'
node .\wps-email-login.mjs --cookie-out .\cookie.txt
```

- Default mode is headless Chrome/Edge. If the headless attempt is challenged
  or fails, the helper automatically retries once with a visible browser.
  Pass `--headed` (or set `WPS_HEADLESS=0`) to start headed.
- On success stdout is **one JSON object**:
  `{"result":"ok","email":"...","userid":1662033382,"loginmode":"email:n***o@nwafu.edu.cn","cookie_bytes":1400}`.
- Diagnostics (CV scores, drag offsets, retry state) go to **stderr**. The raw
  password, cookie values and tokens are never printed.
- `--cookie-out PATH` atomically writes the raw `Cookie` header value (all
  `.wps.cn` cookies joined with `; `, no trailing newline).
- Exit code is non-zero on failure.

### Options

| option / env | meaning |
|---|---|
| `WPS_EMAIL`, `WPS_PASSWORD` | required account credentials (passed via environment) |
| `--cookie-out PATH` | write the raw `Cookie` header value to PATH |
| `--headed` / `WPS_HEADLESS=0` | start with a visible Chrome/Edge window |
| `--keep-browser` | leave the browser open for debugging |
| `--timeout-ms N` | wait for captcha/login before failure (default 45000) |
| `--json` | accepted; stdout is always one JSON summary line |
| `WPS_BROWSER_PATH` | explicit Chrome/Edge executable |
| `WPS_NODE` | explicit Node.js executable when OpenList launches the `.mjs` helper |
| `WPS_DRAG_DX` | debug: skip CV and drag this CSS pixel offset |

## How OpenList uses it

The WPS driver invokes the helper as a subprocess with `WPS_EMAIL` and
`WPS_PASSWORD` in the environment (never in argv), an isolated temp
`--cookie-out` path, and a bounded timeout. It reads and validates the cookie
file, verifies the session with `account.kdocs.cn/api/v3/islogin`, then
persists the cookie exactly like a manually supplied one.

Helper discovery order (`drivers/wps/wps_email_login.go`):

1. `wps_email_helper` driver field (helper file or its directory);
2. `OPENLIST_WPS_EMAIL_HELPER`, `WPS_EMAIL_HELPER`, or `WPS_EMAIL_HELPER_DIR`;
3. `tools/wps-email-login/` next to the OpenList executable;
4. `tools/wps-email-login/` (or `wps-email-login/`) directly under the process
   working directory. Parent directories are **not** searched.

Inside a helper directory, a standalone `wps-email-login-helper.exe` /
`wps-email-login.exe` is preferred over `wps-email-login.mjs`. Node scripts are
run with `node` (or `WPS_NODE`).

**Trust boundary:** a helper found by auto-discovery receives the plaintext
`WPS_PASSWORD` through its environment and is executed locally. Auto-discovery
therefore only checks the executable-adjacent and current-working-directory
locations (never parent directories). When starting OpenList from an
untrusted directory or from a package subdirectory (`go test ./drivers/wps`),
set `wps_email_helper` / `WPS_EMAIL_HELPER` explicitly, or place the helper
next to the executable. An explicitly configured path that no longer exists
fails with an error and never silently falls back to another discovered
helper; the helper path actually used is logged at Info level.

Credentials can be configured with the `wps_email` / `wps_password` driver
fields or, as an environment fallback, `WPS_EMAIL` / `WPS_PASSWORD`.
`wps_email_headed=true` passes `--headed`. One helper invocation contains the
helper's own headless + headed fallback; the driver does not add unbounded
retries. `wps_email_helper` and the credentials are documented in
`drivers/wps/docs/13-wps-email-password-login.md`.

## Files

- `wps-email-login.mjs` — helper entry point (pure-JS CV, SHA-256
  `ECF4F80B86C07C8575FC6A259370F8D5A7E0C21AE3FB1B14FEDB675559593CC6`).
- `node_modules/playwright-core/` — runtime dependency (Apache-2.0).
- `package.json`, `package-lock.json` — dependency pin (`playwright-core`
  1.66.1).
- `spec.md` — captured WPS native login protocol and reverse-engineering
  notes; contains no real password or cookie values.

At runtime the helper may create `captures/run-*/` (captcha images and `offset.json` for CV
debugging) and `captures/timeout-*.png` under this directory. They are ignored by
`.gitignore`, contain no credentials or cookies, and can be deleted at any time.

## Known limits

- Targets the Geetest v4 slide challenge observed for WPS native login. A
  different captcha type or a changed page layout may make the helper fail
  with diagnostics on stderr (to be retried later; avoid rapid repeated logins
  because WPS risk controls may challenge them).
- Requires a local desktop/browser: the helper cannot run in a browserless
  minimal container. `--headed` / `WPS_HEADLESS=0` is the fallback when
  headless is challenged.
- The helper writes the raw cookie only to `--cookie-out`; temporary files and
  the browser profile are ephemeral. Do not commit generated cookies or
  captures.

## ML gap localizer (SlotNet + ONNX, optional onnxruntime-node)

The slider offset is now located by a small ML model instead of the old
shape/correlation heuristic (which failed both 15:26 live puzzles):

- Model: `model/slotnet.onnx` (1.32 MB, 326k params; SHA-256
  `56f82fecfc6e5e1b81363d829a9a9596479a3a1582aa734f4113453018006a6a2`).
  Code: `slotnet.mjs` (pure-JS darkness map + silhouette matched filter ->
  top-6 candidates -> CNN re-score via `onnxruntime-node`).
- Pipeline: matched filter (darkness × slice alpha) proposes candidates; SlotNet
  re-scores them; when slice content correlates strongly (>=0.86) within ±4 px,
  that sharper dx is used (`ml+corr_refine`). Any ML/ORT error falls back to the
  legacy shape/correlation CV; `--no-ml` or `WPS_USE_ML=0` forces legacy.
- `ypos` is converted from CSS to natural px (`(sliceBox.y-bgBox.y)*300/bgBox.width`)
  before candidate search: the widget renders ~286.7 px wide in a 1366×900
  viewport, so raw CSS ypos shifted the band by up to 5 px.
- Dataset/held-out: 161 unique WPS/GeeTest v4 bg+slice pairs
  (`sdk/slider-ml/data`); 28-sample held-out ML 27/28 within ±3 px (96.4%) vs
  legacy heuristic 17/28 (60.7%); JS+ONNX reproduces it; median inference 45.5 ms
  (eval_js.mjs). Labels are matched-filter pseudo-labels (±1-2 px noise), not
  human ground truth.
- Live (2026-12-22): **3 full WPS email logins through the ML path**, all via the
  headed browser (1× `solver:"ml"` dx=105, 2× `"ml+corr_refine"` dx=106,129). 3
  pass / 8 drag failures overall; 0/5 straight-headless, 3/6 headed. GeeTest's dx
  tolerance is tight (a 1-2 px error fails) and page-flow puzzles differ from
  direct-load ones; see `sdk/slider-ml/README.md` for the attempt table and limits.
- Dependency: `onnxruntime-node` is an `optionalDependencies` entry (~293 MB
  native, installed by `npm install`, not committed). Without it the helper
  still works via legacy CV. Install: `cd tools/wps-email-login && npm install`.
- stdout JSON gained `"solver"`; per-run `captures/run-*/ml.json` records the
  candidates/probabilities. No credentials/cookies are stored in captures.
- Dataset/model/scripts are MIT; onnxruntime-node is MIT; see
  `sdk/slider-ml/README.md` for licenses and full metrics.

### 2026-12-23 — SilhouetteSnap + confidence-gated content refine

- ML picks the gap, then `refineBySilhouette()` snaps dx to the local (±3 px)
  binary IoU peak between the slice alpha silhouette and the darkness map
  (applied only when IoU ≥ 0.50 and gain ≥ 0.002). The content-correlation
  override now runs **only when SlotNet sigmoid prob < 0.5** (previously
  unconditional, which moved two live attempts 1 px off the gap boundary: 185→184
  and 179→180, both failed).
- New solver tags in stdout/logs: `ml+silhouette`, `ml+corr_refine+silhouette`;
  `ml.json`/`offset.json` now include `final_dx`, `soft` (softmax), `snap`.
  Fallback chain unchanged (legacy shape/correlation; `--no-ml`/`WPS_USE_ML=0`;
  `WPS_SLOTNET_MODEL`; ORT missing → legacy).
- Evidence: fresh page-flow 10 + 2 live captures (`sdk/slider-ml/data/pageflow/`);
  before/after + honest limits in `sdk/slider-ml/reports/REPORT-2026-12-23.md`
  and `model/metrics_v2.json`. Exact-dx on fresh page-flow+live: 9/12 (ML only)
  → 11/12 (new), ±1: 12/12; live 184-failure now predicts 185; three old passes
  unchanged. **Live tip**: headless is 0/7 passes while headed is 5/8 (3/4 after
  the ypos fix) — use `--headed` or `WPS_HEADLESS=0` for reliable logins; the
  helper also auto-retries headed after a headless failure.
