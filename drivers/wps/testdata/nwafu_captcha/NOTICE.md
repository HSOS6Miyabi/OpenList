# NOTICE — NWAFU CAS slider captcha fixtures

The three image pairs in `case1/`, `case2/`, `case3/` are real
`GET /authserver/common/openSliderCaptcha.htl` responses (JPEG background and
transparent PNG puzzle piece) captured for the NWAFU CAS slider captcha. They
contain no cookies, tokens or account data. The same fixture images are kept
by the CloudSync repository at `sdk/rust/tests/fixtures/nwafu_captcha/`.

Expected hole coordinates and `safeSecure` keys used by the Go tests:

| case | hole (x,y) | piece side | bigImage | safeSecure key |
|---|---|---|---|---|
| case1 | 234,152 | 90 | 590×360 | `ORsqNMxap38NF8Xc` |
| case2 | 215,115 | 90 | 590×360 | `WaBWyk8aOKIJAf5l` |
| case3 | 221,106 | 82 | 500×332 | `PIVLlIoYrTPQ7nzq` |

The Go implementation in `drivers/wps/nwafu_captcha.go` is an independent
port/reimplementation of the protocol and algorithm in CloudSync's
`sdk/rust/src/captcha.rs` (MIT). The protocol flow
(`toSliderCaptcha` → `openSliderCaptcha` → `verifySliderCaptcha`), the display
coordinate conversion `moveLength = hole_x * 280 / bigImageWidth`, and the
general shape of the 19–22 point smoothstep drag track follow the open-source
`nju-unified-auth` 0.1.0 crate (author: nju-cli, MIT):

- https://crates.io/crates/nju-unified-auth
- https://docs.rs/nju-unified-auth/latest

The image decoding, alpha-outline/white-stroke correlation, AES signing and
track generation here are a pure-Go standard-library implementation with no
copied upstream source. Retain this attribution and the upstream MIT license
when redistributing the solver/fixtures.

Only the Go standard library is used at build/run time (`image/jpeg`,
`image/png`, `crypto/aes`, `crypto/cipher`, `crypto/rand`); no third-party
models, fonts or binaries are bundled.
