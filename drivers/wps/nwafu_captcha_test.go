package wps

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The three fixtures are real openSliderCaptcha.htl image pairs (bigImage JPEG
// and transparent smallImage PNG) captured from authserver.nwafu.edu.cn. They
// contain no cookies or account data. Expected hole coordinates/keys were
// confirmed live by the CloudSync Rust SDK regression suite.
var nwafuCaptchaFixtures = []struct {
	name       string
	x          int
	y          int
	pieceSide  int
	safeKey    string
	bigWidth   int
	bigHeight  int
	moveLength float64
}{
	{name: "case1", x: 234, y: 152, pieceSide: 90, safeKey: "ORsqNMxap38NF8Xc", bigWidth: 590, bigHeight: 360, moveLength: 234.0 * 280.0 / 590.0},
	{name: "case2", x: 215, y: 115, pieceSide: 90, safeKey: "WaBWyk8aOKIJAf5l", bigWidth: 590, bigHeight: 360, moveLength: 215.0 * 280.0 / 590.0},
	{name: "case3", x: 221, y: 106, pieceSide: 82, safeKey: "PIVLlIoYrTPQ7nzq", bigWidth: 500, bigHeight: 332, moveLength: 221.0 * 280.0 / 500.0},
}

func nwafuCaptchaFixture(t *testing.T, caseName, filename string) []byte {
	t.Helper()
	data, err := nwafuCaptchaFixtureBytes(caseName, filename)
	if err != nil {
		t.Fatalf("read captcha fixture %s/%s: %v", caseName, filename, err)
	}
	return data
}

func nwafuCaptchaFixtureBytes(caseName, filename string) ([]byte, error) {
	return os.ReadFile(filepath.Join("testdata", "nwafu_captcha", caseName, filename))
}

func nwafuCaptchaChallenge(t *testing.T, caseName string) *nwafuSliderChallenge {
	t.Helper()
	return &nwafuSliderChallenge{
		BigImage:   base64.StdEncoding.EncodeToString(nwafuCaptchaFixture(t, caseName, "bigImage.jpg")),
		SmallImage: base64.StdEncoding.EncodeToString(nwafuCaptchaFixture(t, caseName, "smallImage.png")),
	}
}

// nwafuDecryptSliderSign reproduces the server-side check: skip the first 64
// plaintext characters (four AES blocks), decrypt the remaining blocks chained
// from the previous ciphertext block, then strip PKCS#7 padding.
func nwafuDecryptSliderSignRaw(sign string, key []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(sign)
	if err != nil {
		return "", fmt.Errorf("decode sign base64: %w", err)
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return "", fmt.Errorf("sign ciphertext length %d is not a multiple of the AES block size", len(raw))
	}
	if len(raw) < 5*aes.BlockSize {
		return "", fmt.Errorf("sign ciphertext too short: %d bytes", len(raw))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("aes key: %w", err)
	}
	iv := raw[3*aes.BlockSize : 4*aes.BlockSize]
	out := make([]byte, len(raw)-4*aes.BlockSize)
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, raw[4*aes.BlockSize:])
	pad := int(out[len(out)-1])
	if pad <= 0 || pad > aes.BlockSize || pad > len(out) {
		return "", fmt.Errorf("invalid PKCS#7 padding %d", pad)
	}
	for _, b := range out[len(out)-pad:] {
		if int(b) != pad {
			return "", fmt.Errorf("invalid PKCS#7 padding bytes: %v", out[len(out)-pad:])
		}
	}
	return string(out[:len(out)-pad]), nil
}

func nwafuDecryptSliderSign(t *testing.T, sign string, key []byte) string {
	t.Helper()
	plain, err := nwafuDecryptSliderSignRaw(sign, key)
	if err != nil {
		t.Fatalf("decrypt slider sign: %v", err)
	}
	return plain
}

func TestNWAFUSliderDetectsHoleInRealFixtures(t *testing.T) {
	for _, tc := range nwafuCaptchaFixtures {
		t.Run(tc.name, func(t *testing.T) {
			big := nwafuCaptchaFixture(t, tc.name, "bigImage.jpg")
			small := nwafuCaptchaFixture(t, tc.name, "smallImage.png")
			target, err := nwafuDetectSliderTarget(big, small)
			if err != nil {
				t.Fatalf("detect target: %v", err)
			}
			if target.X != tc.x || target.Y != tc.y {
				t.Fatalf("hole = (%d,%d), want (%d,%d)", target.X, target.Y, tc.x, tc.y)
			}
			if target.PieceWidth != tc.pieceSide || target.PieceHeight != tc.pieceSide {
				t.Fatalf("piece = %dx%d, want %dx%d", target.PieceWidth, target.PieceHeight, tc.pieceSide, tc.pieceSide)
			}
			if target.BigWidth != tc.bigWidth || target.BigHeight != tc.bigHeight {
				t.Fatalf("big image = %dx%d, want %dx%d", target.BigWidth, target.BigHeight, tc.bigWidth, tc.bigHeight)
			}
			if target.Score <= 40.0 {
				t.Fatalf("weak template score %.2f, want > 40", target.Score)
			}
			if math.Abs(target.MoveLength-tc.moveLength) > 1e-9 {
				t.Fatalf("moveLength = %.15f, want %.15f", target.MoveLength, tc.moveLength)
			}
		})
	}
}

func TestNWAFUSliderSafeSecureKey(t *testing.T) {
	for _, tc := range nwafuCaptchaFixtures {
		small := nwafuCaptchaFixture(t, tc.name, "smallImage.png")
		key, err := nwafuSliderSafeSecureKey(small)
		if err != nil {
			t.Fatalf("%s: safeSecure key: %v", tc.name, err)
		}
		if string(key) != tc.safeKey {
			t.Fatalf("%s: safeSecure key = %q, want %q", tc.name, key, tc.safeKey)
		}
		if !bytes.Equal(key, small[len(small)-16:]) {
			t.Fatalf("%s: ASCII tail should be copied as raw bytes", tc.name)
		}
	}
	raw := make([]byte, 0, 17)
	for i := byte(0); i < 16; i++ {
		raw = append(raw, i)
	}
	if key, err := nwafuSliderSafeSecureKey(raw); err != nil || !bytes.Equal(key, raw[:16]) {
		t.Fatalf("binary tail key = %v, err=%v; want first 16 raw bytes", key, err)
	}
	raw = append(raw[:0], []byte("0123456789abcde")...)
	raw = append(raw, 0xff)
	if key, err := nwafuSliderSafeSecureKey(raw); err != nil || !bytes.Equal(key, append([]byte("0123456789abcde"), 0xc3, 0xbf)) {
		t.Fatalf("non-ASCII tail key = %v, err=%v; want UTF-8 U+00FF tail", key, err)
	}
	if _, err := nwafuSliderSafeSecureKey([]byte("short")); err == nil {
		t.Fatal("safeSecure accepted a short smallImage")
	}
}

func TestNWAFUSliderSignRoundTripAndRandomBlind(t *testing.T) {
	key := []byte("ORsqNMxap38NF8Xc")
	payload := `{"canvasLength":280,"moveLength":81.15254237288136,"tracks":[{"a":1,"b":0,"c":29}]}`

	sign1, err := nwafuEncryptSliderSign(payload, key)
	if err != nil {
		t.Fatalf("encrypt sign: %v", err)
	}
	sign2, err := nwafuEncryptSliderSign(payload, key)
	if err != nil {
		t.Fatalf("encrypt sign (second): %v", err)
	}
	if sign1 == sign2 {
		t.Fatal("two encryptions of the same payload produced the same sign; IV/blind should be random")
	}
	for i, sign := range []string{sign1, sign2} {
		if got := nwafuDecryptSliderSign(t, sign, key); got != payload {
			t.Fatalf("sign %d decrypts to %q, want %q", i+1, got, payload)
		}
	}

	// With all-zero random bytes the random-blind prefix is 64 'A's and the IV
	// is 16 'A's (A is the first CAS AES alphabet character). Verify the exact
	// plaintext layout by decrypting the whole ciphertext with that IV.
	previous := nwafuRandReader
	nwafuRandReader = bytes.NewReader(make([]byte, 80))
	t.Cleanup(func() { nwafuRandReader = previous })
	sign, err := nwafuEncryptSliderSign(payload, key)
	if err != nil {
		t.Fatalf("encrypt sign with deterministic reader: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(sign)
	if err != nil {
		t.Fatalf("decode deterministic sign: %v", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes key: %v", err)
	}
	plain := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, bytes.Repeat([]byte{'A'}, aes.BlockSize)).CryptBlocks(plain, raw)
	pad := int(plain[len(plain)-1])
	plain = plain[:len(plain)-pad]
	if got := string(plain[:64]); got != strings.Repeat("A", 64) {
		t.Fatalf("blind prefix = %q, want 64 A characters", got)
	}
	if got := string(plain[64:]); got != payload {
		t.Fatalf("plaintext after blind = %q, want payload", got)
	}

	if _, err := nwafuEncryptSliderSign(payload, []byte("too-short-key")); err == nil {
		t.Fatal("encrypt sign accepted an invalid AES key length")
	}
}

type nwafuRawSliderPayload struct {
	CanvasLength int             `json:"canvasLength"`
	MoveLength   json.RawMessage `json:"moveLength"`
	Tracks       []struct {
		A json.RawMessage `json:"a"`
		B int             `json:"b"`
		C int64           `json:"c"`
	} `json:"tracks"`
}

func TestNWAFUSliderTrackShapeAndJSON(t *testing.T) {
	for _, moveLength := range []float64{96.33898305084746, 102.03389830508475, 104.88135593220339, 123.75, 100.0, 0.25} {
		for iteration := 0; iteration < 12; iteration++ {
			payload, err := nwafuGenerateSliderTrack(moveLength)
			if err != nil {
				t.Fatalf("generate track(%v): %v", moveLength, err)
			}
			if payload.CanvasLength != nwafuSliderCanvasWidth {
				t.Fatalf("canvasLength = %d, want 280", payload.CanvasLength)
			}
			if float64(payload.MoveLength) != moveLength {
				t.Fatalf("moveLength = %v, want %v", payload.MoveLength, moveLength)
			}
			n := len(payload.Tracks)
			if n < 19 || n > 22 {
				t.Fatalf("track count = %d, want 19..22", n)
			}
			rawJSON, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			prefix := `{"canvasLength":280,"moveLength":`
			if !strings.HasPrefix(string(rawJSON), prefix) {
				t.Fatalf("payload JSON = %s, want prefix %s", rawJSON, prefix)
			}
			var raw nwafuRawSliderPayload
			if err := json.Unmarshal(rawJSON, &raw); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			moveText := strings.TrimSpace(string(raw.MoveLength))
			if decoded, _ := json.Number(moveText).Float64(); math.Abs(decoded-moveLength) > 1e-12 {
				t.Fatalf("JSON moveLength = %s, want %.15f", moveText, moveLength)
			}
			if !strings.Contains(moveText, ".") {
				t.Fatalf("JSON moveLength = %s, want a float literal", moveText)
			}
			previous := 0.0
			var total int64
			for i, track := range payload.Tracks {
				aText := strings.TrimSpace(string(raw.Tracks[i].A))
				a, err := json.Number(aText).Float64()
				if err != nil {
					t.Fatalf("track %d a = %s: %v", i, aText, err)
				}
				if a < previous || a < 0 || a > moveLength+1e-12 {
					t.Fatalf("track %d a = %v after %v (moveLength %v): not monotonic/bounded", i, a, previous, moveLength)
				}
				previous = a
				if i < n-1 && strings.Contains(aText, ".") {
					t.Fatalf("intermediate track %d a = %s, want an integer", i, aText)
				}
				if i == n-1 {
					if aText != moveText {
						t.Fatalf("final track a = %s, want the float moveLength %s", aText, moveText)
					}
					if track.B != 0 {
						t.Fatalf("final track b = %d, want 0", track.B)
					}
				}
				if track.B < -1 || track.B > 1 {
					t.Fatalf("track %d b = %d, want -1..1", i, track.B)
				}
				switch {
				case i <= 1:
					if track.C < 45 || track.C > 85 {
						t.Fatalf("track %d c = %d, want 45..85", i, track.C)
					}
				case i == n-1:
					if track.C < 400 || track.C > 700 {
						t.Fatalf("final track c = %d, want 400..700", track.C)
					}
				case i >= n-3:
					if track.C < 70 || track.C > 160 {
						t.Fatalf("track %d c = %d, want 70..160", i, track.C)
					}
				default:
					if track.C < 28 || track.C > 38 {
						t.Fatalf("track %d c = %d, want 28..38", i, track.C)
					}
				}
				total += track.C
			}
			if total < 1000 || total > 1900 {
				t.Fatalf("sum(c) = %d, want a human-like 1000..1900 ms", total)
			}
		}
	}
	if _, err := nwafuGenerateSliderTrack(math.NaN()); err == nil {
		t.Fatal("generate track accepted NaN")
	}
	if _, err := nwafuGenerateSliderTrack(-1); err == nil {
		t.Fatal("generate track accepted a negative moveLength")
	}
}

func TestNWAFUSliderFullSolutionOnRealFixtures(t *testing.T) {
	for _, tc := range nwafuCaptchaFixtures {
		t.Run(tc.name, func(t *testing.T) {
			solution, err := nwafuSolveSliderChallenge(nwafuCaptchaChallenge(t, tc.name))
			if err != nil {
				t.Fatalf("solve challenge: %v", err)
			}
			if solution.Target.X != tc.x || solution.Target.Y != tc.y {
				t.Fatalf("hole = (%d,%d), want (%d,%d)", solution.Target.X, solution.Target.Y, tc.x, tc.y)
			}
			if math.Abs(float64(solution.Payload.MoveLength)-tc.moveLength) > 1e-12 {
				t.Fatalf("payload moveLength = %v, want %v", solution.Payload.MoveLength, tc.moveLength)
			}
			if len(solution.Payload.Tracks) < 19 || len(solution.Payload.Tracks) > 22 {
				t.Fatalf("track count = %d, want 19..22", len(solution.Payload.Tracks))
			}
			var sum int64
			for _, p := range solution.Payload.Tracks {
				sum += p.C
			}
			if solution.WaitMS != sum {
				t.Fatalf("waitMS = %d, want sum(c) = %d", solution.WaitMS, sum)
			}
			if solution.WaitMS < 1000 || solution.WaitMS > 1900 {
				t.Fatalf("waitMS = %d, want 1000..1900", solution.WaitMS)
			}
			key, err := nwafuSliderSafeSecureKey(nwafuCaptchaFixture(t, tc.name, "smallImage.png"))
			if err != nil {
				t.Fatalf("safeSecure key: %v", err)
			}
			if string(key) != tc.safeKey {
				t.Fatalf("safeSecure key = %q, want %q", key, tc.safeKey)
			}
			if decrypted := nwafuDecryptSliderSign(t, solution.Sign, key); decrypted != solution.PayloadJSON {
				t.Fatalf("sign decrypts to %q, want exact payload %q", decrypted, solution.PayloadJSON)
			}
			if !strings.HasPrefix(solution.PayloadJSON, `{"canvasLength":280,"moveLength":`) {
				t.Fatalf("payload JSON = %s", solution.PayloadJSON)
			}
			another, err := nwafuEncryptSliderSign(solution.PayloadJSON, key)
			if err != nil {
				t.Fatalf("second sign: %v", err)
			}
			if another == solution.Sign {
				t.Fatal("signing the same payload twice returned the same sign")
			}
			if decrypted := nwafuDecryptSliderSign(t, another, key); decrypted != solution.PayloadJSON {
				t.Fatalf("second sign decrypts to %q", decrypted)
			}
		})
	}
}

func TestNWAFUSliderSolverRejectsMalformedChallenges(t *testing.T) {
	big := nwafuCaptchaFixture(t, "case1", "bigImage.jpg")
	small := nwafuCaptchaFixture(t, "case1", "smallImage.png")
	cases := []struct {
		name      string
		challenge nwafuSliderChallenge
	}{
		{name: "empty big", challenge: nwafuSliderChallenge{SmallImage: base64.StdEncoding.EncodeToString(small)}},
		{name: "empty small", challenge: nwafuSliderChallenge{BigImage: base64.StdEncoding.EncodeToString(big)}},
		{name: "invalid base64", challenge: nwafuSliderChallenge{BigImage: "%%%not-base64%%%", SmallImage: base64.StdEncoding.EncodeToString(small)}},
		{name: "swapped formats", challenge: nwafuSliderChallenge{
			BigImage:   base64.StdEncoding.EncodeToString(small),
			SmallImage: base64.StdEncoding.EncodeToString(big),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := nwafuSolveSliderChallenge(&tc.challenge); err == nil {
				t.Fatal("solver accepted a malformed challenge")
			}
		})
	}
	if _, err := nwafuSolveSliderChallenge(nil); err == nil {
		t.Fatal("solver accepted a nil challenge")
	}
}

func TestNWAFUShouldRetryPasswordWithCaptcha(t *testing.T) {
	const maxAttempts = 3
	// A captcha-worded error with a refreshed form always retries.
	for _, message := range []string{"图形动态码错误", "验证码错误", "滑块验证失败", "Captcha rejected"} {
		if !nwafuShouldRetryPasswordWithCaptcha(1, maxAttempts, true, false, message) {
			t.Errorf("captcha error %q should retry", message)
		}
	}
	// Wrong credentials never retry, even if the precheck had failed.
	for _, message := range []string{"您提供的用户名或者密码有误", "用户名或密码有误", "用户名或密码错误", "密码错误"} {
		if nwafuShouldRetryPasswordWithCaptcha(1, maxAttempts, true, true, message) {
			t.Errorf("wrong-credential error %q should not retry", message)
		}
		if nwafuShouldRetryPasswordWithCaptcha(1, maxAttempts, true, false, message) {
			t.Errorf("wrong-credential error %q should not retry without precheck failure", message)
		}
	}
	// When the precheck failed, ambiguous non-credential errors retry.
	for _, message := range []string{"HTTP 401", "登录失败，请稍后再试"} {
		if !nwafuShouldRetryPasswordWithCaptcha(1, maxAttempts, true, true, message) {
			t.Errorf("ambiguous error %q after precheck failure should retry", message)
		}
		if nwafuShouldRetryPasswordWithCaptcha(1, maxAttempts, true, false, message) {
			t.Errorf("ambiguous error %q without precheck failure should not retry", message)
		}
	}
	// No refreshed form or exhausted attempt budget: never retry.
	if nwafuShouldRetryPasswordWithCaptcha(1, maxAttempts, false, true, "验证码错误") {
		t.Error("should not retry without a refreshed form")
	}
	if nwafuShouldRetryPasswordWithCaptcha(maxAttempts, maxAttempts, true, true, "验证码错误") {
		t.Error("should not retry after the attempt budget is exhausted")
	}
}

func TestNWAFUCaptchaConfigFromEnv(t *testing.T) {
	t.Setenv(nwafuCaptchaSliderEnv, "")
	t.Setenv(nwafuCaptchaForceEnv, "")
	t.Setenv(nwafuCaptchaTraceEnv, "")
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "")
	cfg := nwafuCaptchaConfigFromEnv()
	if !cfg.SolveSlider || cfg.Force || cfg.Trace || cfg.MaxAttempts != nwafuCaptchaDefaultMaxAttempts {
		t.Fatalf("default config = %+v", cfg)
	}
	for _, off := range []string{"off", "0", "false", "no", "disabled", " OFF "} {
		t.Setenv(nwafuCaptchaSliderEnv, off)
		if nwafuCaptchaConfigFromEnv().SolveSlider {
			t.Errorf("NWAFU_CAPTCHA_SLIDER=%q should disable solving", off)
		}
	}
	for _, on := range []string{"on", "1", "true", "yes", "enabled", "unexpected"} {
		t.Setenv(nwafuCaptchaSliderEnv, on)
		if !nwafuCaptchaConfigFromEnv().SolveSlider {
			t.Errorf("NWAFU_CAPTCHA_SLIDER=%q should keep solving enabled", on)
		}
	}
	t.Setenv(nwafuCaptchaSliderEnv, "")
	t.Setenv(nwafuCaptchaForceEnv, "1")
	t.Setenv(nwafuCaptchaTraceEnv, " TRUE ")
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "5")
	cfg = nwafuCaptchaConfigFromEnv()
	if !cfg.SolveSlider || !cfg.Force || !cfg.Trace || cfg.MaxAttempts != 5 {
		t.Fatalf("override config = %+v", cfg)
	}
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "0")
	if got := nwafuCaptchaConfigFromEnv().MaxAttempts; got != 1 {
		t.Fatalf("max attempts 0 clamped to %d, want 1", got)
	}
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "999")
	if got := nwafuCaptchaConfigFromEnv().MaxAttempts; got != nwafuCaptchaMaxAttemptsLimit {
		t.Fatalf("max attempts 999 clamped to %d, want %d", got, nwafuCaptchaMaxAttemptsLimit)
	}
	t.Setenv(nwafuCaptchaMaxAttemptsEnv, "not-a-number")
	if got := nwafuCaptchaConfigFromEnv().MaxAttempts; got != nwafuCaptchaDefaultMaxAttempts {
		t.Fatalf("invalid max attempts = %d, want default %d", got, nwafuCaptchaDefaultMaxAttempts)
	}
}
