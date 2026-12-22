# NWAFU image-captcha YOLO11n helper (native ONNX Runtime, no Python)

This directory is OpenList's bundled, offline recognizer for the legacy NWAFU
CAS image captcha (`captchaSwitch=1`, 80×30 JPEG, 4 characters) served by
`GET https://authserver.nwafu.edu.cn/authserver/getCaptcha.htl`.

It is used by `drivers/wps` only when the CAS login page says `captchaSwitch=1`
and a captcha is required. The default production flow (`captchaSwitch=2`,
jigsaw slider) remains the built-in pure-Go solver in `drivers/wps/nwafu_captcha.go`.

## Layout

| Path | Purpose |
|---|---|
| `bin/nwafu-captcha-yolo.exe` | Native Windows x64 helper (24.2 MB); ONNX Runtime 1.31 core statically linked, no Python or pip packages at runtime |
| `bin/nwafu-captcha-yolo.cmd` | Batch wrapper; prefers the `.exe` beside it and only falls back to the Python script if the exe is missing |
| `bin/DirectML.dll` | Optional DirectML execution-provider DLL (18.5 MB) |
| `bin/onnxruntime_providers_cuda.dll`, `bin/onnxruntime_providers_shared.dll` | Optional CUDA execution-provider DLLs (93.8 MB + 10 KB); CUDA/cuDNN runtime itself is not bundled |
| `models/nwafu-captcha-yolo.onnx` | YOLO11n fine-tune, static `1×3×192×192 → 1×59×756`, 55-class charset (10.5 MB) |
| `models/metadata.json` | Model provenance, charset and SHA-256 |
| `scripts/predict.py`, `requirements*.txt` | Optional Python fallback used only by the `.cmd` wrapper when the native exe is absent (`onnxruntime`, `numpy`, `pillow`) |
| `native/` | Rust source + `Cargo.toml`/`Cargo.lock` for the native helper |
| `README.upstream.md`, `NOTICE.md`, `LICENSE-*.txt` | Upstream package documentation, attribution and licenses |

The full directory is ~141 MiB (~148 MB) because the optional CUDA provider DLL is
included as distribution intended. CPU-only operation needs only the exe and
the ONNX model. Put the helper under `tools/captcha-yolo/bin` beside the
OpenList executable (or under the working directory).

## OpenList integration

`drivers/wps/nwafu_login.go` reads `captchaSwitch` from the current CAS login
page (`captchaSwitch\s*=\s*["']?(\d+)`; missing/invalid defaults to `2`).
On each password attempt:

1. `checkNeedCaptcha` is asked as before (a failure defers to the password
   response).
2. If a captcha is needed and `captchaSwitch == 1`, OpenList does
   `GET /authserver/getCaptcha.htl` on the same CAS session (login-page
   Referer, `X-Requested-With: XMLHttpRequest`, `Accept: image/*`), requires a
   JPEG response, writes it to a private temp file, and runs the helper
   **one-shot** with:

   ```
   <helper> <temp.jpg> --json --provider <auto|cpu|dml|cuda|winml>
   ```

   (`--provider auto` by default; `NWAFU_CAPTCHA_YOLO_PROVIDER` overrides it.)
3. The helper's JSON `text` must be exactly 4 ASCII alphanumeric characters
   (case preserved). The temp image is removed before returning.
4. The answer is submitted as the password form's `captcha` field.
5. If CAS rejects the password POST with a captcha-worded error and a
   refreshed `pwdFromId` form, OpenList re-parses `execution`, `lt`,
   `pwdEncryptSalt` and `captchaSwitch` from the refreshed page, fetches a
   **new** getCaptcha image, solves it and retries. The retry count is bounded
   by `NWAFU_CAPTCHA_MAX_ATTEMPTS` (default 3, range 1–10). A clear wrong
   password is never retried.
6. When `captchaSwitch != 1`, the existing in-process slider solver runs
   unchanged; `NWAFU_CAPTCHA_SLIDER=off` still disables it.

Helper failures (missing helper, strict provider failure exit 3, timeout,
bad JSON, invalid answer) return a non-retryable `cas-captcha` error; the
helper stderr tail (bounded) is included for diagnosis.

### Configuration

| Setting | Meaning |
|---|---|
| Addition `nwafu_captcha_yolo_cmd` | Optional explicit helper `.exe`/`.cmd`/`.bat`/`.py` path, or a directory containing a standard helper name. Highest precedence. |
| `NWAFU_CAPTCHA_YOLO_CMD` (alias `OPENLIST_NWAFU_YOLO`) | Helper path when the Addition field is empty. |
| Auto-discovery | `tools/captcha-yolo/bin/nwafu-captcha-yolo.exe` (then `.cmd`/`.bat`) beside the OpenList executable, then under the current working directory. Parent directories are not searched. |
| `NWAFU_CAPTCHA_YOLO_PROVIDER` | `auto` (default: CUDA → DirectML → CPU), `cpu`, `dml`, `cuda`, `winml`. Invalid values fail with a clear error before helper launch. |
| `NWAFU_CAPTCHA_YOLO_MODEL` | Optional model override inherited by the native helper. Defaults to `../models/nwafu-captcha-yolo.onnx` relative to the exe. |
| `NWAFU_CAPTCHA_IMAGE` | `off|0|false|no|disabled` disables switch=1 solving (clear `cas-captcha` error). Default on. |
| `NWAFU_CAPTCHA_MAX_ATTEMPTS` | 1–10, default 3; bounds password/captcha retries (and fresh slider challenges). |
| `NWAFU_CAPTCHA_TRACE=1` | Logs recognized text/confidence/provider and fallback metadata (no credentials). |
| `NWAFU_CAPTCHA_FORCE=1` | Existing test hook: forces a captcha solve when the precheck says false; follows the page's `captchaSwitch`. |

`auto` provider fallback is expected on machines without a supported
accelerator: the helper records every failed attempt in `fallback_reason`
(for example missing `cublasLt64_13.dll` for CUDA or "No devices detected"
for DirectML on a virtual display), then uses the next provider. Explicit
`dml`/`cuda` are strict; `winml` is not an ONNX Runtime execution provider in
this build (use `dml`, which is WinML's accelerator).

### RAM unload / one-shot semantics

OpenList does not keep a recognizer daemon, session or model in its own
process. Each solve spawns a short-lived helper process; the ONNX session is
released before exit and process termination reclaims all remaining model
pages. Upstream measurements (`native/README.md`): working set 41.8 MiB after
session load → 0.14 MiB after release in a `--repeat` run; cold CPU one-shot
process wall time ~0.3–0.8 s including failed CUDA/DML probes. The 25 MB exe
and 10.5 MB model remain on disk; they are not resident while OpenList is idle.

## Evidence (2026-12-22, Windows x64 VM, no GPU)

* `go test ./drivers/wps -count=1` — full WPS driver suite passes (14.0 s),
  including existing slider mock tests and the new switch=1 tests.
* New tests (`drivers/wps/nwafu_captcha_image_test.go`, `nwafu_captcha_image_exec_windows.go`):
  * fake helper subprocess through the real `.cmd`/`cmd.exe` and temp-file
    path (wrapper directory contains a space): switch=1 success,
    `--json --provider auto`, helper invoked once, temp removed;
  * wrong first answer → refreshed page (rotated execution/salt) → new
    getCaptcha image → second helper call → success; slider endpoints not
    called;
  * precheck false → captcha-worded 401 on switch=1 refreshed form → image
    solve on retry → success;
  * retry budget `NWAFU_CAPTCHA_MAX_ATTEMPTS=2` → exactly 2 posts/fetches/
    helper calls, failure, no session published;
  * disabled (`NWAFU_CAPTCHA_IMAGE=off`), missing helper, invalid provider,
    helper exit 3 (strict provider failure), non-JSON output and invalid
    answer all fail clearly with no password POST and temp cleanup;
  * `NWAFU_CAPTCHA_YOLO_PROVIDER=cpu` reaches the helper as `--provider cpu`;
    Addition path beats env; env beats auto-discovery; exe dir beats cwd.
* Bundled native exe run through the Go invocation path on sampled real
  captchas from the upstream dataset: `img_0000.jpg` → `jxrx` (conf 0.979),
  `img_0001.jpg` → `XpiE` (conf 0.910), matching labels; a 12-image spot check
  produced 12/12 exact strings (48/48 characters), CPU ~15 ms inference,
  provider `cpu` after CUDA/DML fallback.
* Live endpoint: fresh `GET https://authserver.nwafu.edu.cn/authserver/getCaptcha.htl`
  returned HTTP 200 `image/jpeg` (1803 bytes, JPEG magic); the bundled helper
  recognized it as `Bash` (confidence 0.961, provider `cpu`, 15.5 ms).
* Production login page currently says `captchaSwitch = "2"`. A forced live
  slider login (`WPS_NWAFU_LIVE_CAPTCHA=1 NWAFU_CAPTCHA_FORCE=1`) still passed:
  2 rejected slider attempts, third `errorCode=1 errorMsg=success`, then
  password/TOTP → WPS `islogin result=ok` (userid 1662033382).
* Live `captchaSwitch=1` login cannot be forced against production without a
  server-side switch; that branch is covered by the httptest mock and the
  native helper is validated separately on real captcha JPEGs.

## Limits

* Native helper is Windows x64 only. Other platforms can point
  `nwafu_captcha_yolo_cmd` at an executable/Python wrapper with the same CLI
  contract; the `.cmd` wrapper's Python fallback uses the copied
  `scripts/predict.py` and needs `onnxruntime`, `numpy`, `pillow`
  (`requirements.txt` / `requirements-accel.txt`) installed. It is never
  needed when the native exe is present.
* The shipped model/charset is fixed to 80×30, 4-slot, 55-class NWAFU image
  captchas. Upstream held-out evaluation: 28/30 full strings (93.3%),
  118/120 characters (98.3%).
* DirectML/CUDA code paths are compiled and selected, but this VM has no
  DirectX 12 or NVIDIA GPU; only CPU inference was executed here. DML/CUDA
  latency and real-GPU correctness remain unmeasured. CUDA additionally
  needs a compatible NVIDIA driver plus CUDA 13/cuDNN 9 runtime DLLs.
* `--provider winml` is an explicit error (WinML is a separate Windows API);
  WinML model-load only was verified upstream.
* `auto` probes CUDA/DML first, so a cold helper may log provider fallback
  stderr and take ~0.5–0.8 s; OpenList only surfaces stderr on non-zero exit.
* Model weights derive from AGPL-3.0 Ultralytics YOLO11n; see `NOTICE.md` and
  `LICENSE-AGPL-3.0.txt`. The native Rust source is MIT (`LICENSE-MIT.txt`),
  ONNX Runtime is MIT, and DirectML/CUDA provider binaries come from the
  ORT 1.31 prebuilt bundle (see `NOTICE.md`).

## Run the native helper manually

```powershell
tools\captcha-yolo\bin\nwafu-captcha-yolo.exe captcha.jpg --json --provider auto
tools\captcha-yolo\bin\nwafu-captcha-yolo.cmd captcha.jpg --text
$env:NWAFU_CAPTCHA_YOLO_PROVIDER = "cpu"
```

Exit codes: 0 ok; 2 usage/incomplete slot decode; 3 provider/model setup
error (strict explicit provider); 1 runtime error. The JSON includes `text`,
`confidence`, `provider_requested`, `provider_used`, `provider_attempts`,
`fallback_reason`, `ms`, `memory` and `unload`.

Upstream documentation is preserved in `README.upstream.md` and
`native/README.md`. Upstream source lives in the sibling CloudSync repository
under `sdk/captcha-yolo`; model provenance is in `models/metadata.json`.
