package wps

// Pure-Go, self-contained solver for the NWAFU CAS jigsaw slider captcha
// (captchaSwitch=2).
//
// Protocol:
//
//	GET  /authserver/common/toSliderCaptcha.htl       -> slider page (280x155 canvas)
//	GET  /authserver/common/openSliderCaptcha.htl     -> {bigImage, smallImage, tagWidth, yHeight}
//	POST /authserver/common/verifySliderCaptcha.htl   -> form sign=<AES(JSON payload)>
//
// The slider hole is located without OCR, a model, a browser or an external
// CLI: smallImage's alpha channel provides the exact jigsaw outline and
// bigImage's white hole outline produces a sharp correlation peak for the
// horizontal offset. The piece's natural y coordinate is preserved by the
// generator, so the search is one-dimensional. moveLength is the display
// coordinate x * 280 / bigImageWidth.
//
// sign uses the same CAS encryptPassword routine as the password field:
// random 64 character blind + JSON payload, random 16 character IV,
// AES-CBC/PKCS#7, standard Base64. The key is the UTF-8 encoding of the last
// 16 atob characters of smallImage (safeSecure).
//
// Only the Go standard library is used (image/jpeg, image/png, crypto/aes,
// crypto/cipher, crypto/rand), so the solver is compiled into the single
// OpenList binary with no runtime dependency.
//
// The protocol and track shape follow the CloudSync Rust SDK implementation
// (sdk/rust/src/captcha.rs, MIT), itself informed by nju-unified-auth
// (MIT); see testdata/nwafu_captcha/NOTICE.md.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strconv"
	"strings"
)

const (
	// nwafuSliderCanvasWidth is the CSS width of #sliderDiv / the slider
	// canvas in longbow.slidercaptcha.js.
	nwafuSliderCanvasWidth = 280
	// nwafuSliderCanvasHeight is the CSS height of the canvas.
	nwafuSliderCanvasHeight = 155
	// nwafuSliderRandomPrefixLen is the number of random characters the CAS
	// encryptPassword routine prepends (the server skips these four AES blocks).
	nwafuSliderRandomPrefixLen = 64
)

// nwafuSliderChallenge is the JSON returned by openSliderCaptcha.htl.
type nwafuSliderChallenge struct {
	BigImage   string `json:"bigImage"`
	SmallImage string `json:"smallImage"`
	TagWidth   int    `json:"tagWidth"`
	YHeight    int    `json:"yHeight"`
}

// nwafuSliderTarget is the located jigsaw hole in natural bigImage pixels.
type nwafuSliderTarget struct {
	X           int
	Y           int
	BigWidth    int
	BigHeight   int
	SmallWidth  int
	SmallHeight int
	PieceWidth  int
	PieceHeight int
	Score       float64
	MoveLength  float64
}

// nwafuJSONFloat marshals a float64 as a JSON number that keeps a decimal
// point for integral values, matching the JavaScript JSON.stringify output of
// the browser's slider payload (moveLength and the final track a are floats).
type nwafuJSONFloat float64

func (f nwafuJSONFloat) MarshalJSON() ([]byte, error) {
	v := float64(f)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, fmt.Errorf("invalid slider JSON number %v", v)
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return []byte(s), nil
}

// nwafuTrackPoint is one drag sample: horizontal offset a (integer for
// intermediate samples, the float moveLength for the final sample), vertical
// wobble b in [-1,1], and inter-sample delay c in milliseconds.
type nwafuTrackPoint struct {
	A any   `json:"a"`
	B int   `json:"b"`
	C int64 `json:"c"`
}

// nwafuSliderPayload is the JSON object encrypted into sign.
type nwafuSliderPayload struct {
	CanvasLength int               `json:"canvasLength"`
	MoveLength   nwafuJSONFloat    `json:"moveLength"`
	Tracks       []nwafuTrackPoint `json:"tracks"`
}

// nwafuSliderSolution is a complete signed solution for one challenge.
type nwafuSliderSolution struct {
	Target      nwafuSliderTarget
	Payload     *nwafuSliderPayload
	PayloadJSON string
	Sign        string
	WaitMS      int64
}

func nwafuDecodeSliderB64(name, encoded string) ([]byte, error) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" {
		return nil, fmt.Errorf("slider captcha %s is empty", name)
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		// Tolerate a missing padding suffix, but keep strict base64 otherwise.
		if raw2, err2 := base64.RawStdEncoding.DecodeString(strings.TrimRight(trimmed, "=")); err2 == nil {
			raw = raw2
		} else {
			return nil, fmt.Errorf("decode slider captcha %s base64: %w", name, err)
		}
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("slider captcha %s decoded to no bytes", name)
	}
	return raw, nil
}

func nwafuDecodeSliderImage(name string, raw []byte, wantFormat string) (image.Image, error) {
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode slider captcha %s %s: %w", name, wantFormat, err)
	}
	if format != wantFormat {
		return nil, fmt.Errorf("slider captcha %s is %s, want %s", name, format, wantFormat)
	}
	return img, nil
}

// nwafuSliderSafeSecureKey derives the AES key the same way the browser's
// safeSecure does: atob(smallImage) yields a JS string of UTF-16 code units;
// the last 16 code units are kept and CryptoJS Utf8.parse encodes them as
// UTF-8. For the ASCII tails seen in practice this equals the last 16 raw
// bytes; non-ASCII tails are widened to 2-byte UTF-8 sequences.
func nwafuSliderSafeSecureKey(smallImage []byte) ([]byte, error) {
	if len(smallImage) < 16 {
		return nil, fmt.Errorf("slider captcha smallImage is shorter than 16 bytes")
	}
	tail := smallImage[len(smallImage)-16:]
	key := make([]byte, 0, 32)
	for _, b := range tail {
		if b < 0x80 {
			key = append(key, b)
		} else {
			// U+0080..U+00FF in UTF-8.
			key = append(key, 0xC0|(b>>6), 0x80|(b&0x3F))
		}
	}
	return key, nil
}

// nwafuEncryptSliderSign replicates CAS encryptPassword(plaintext, safeSecure):
// random64 + plaintext, random 16-character IV, AES-CBC/PKCS#7, Base64.
func nwafuEncryptSliderSign(payload string, key []byte) (string, error) {
	switch len(key) {
	case 16, 24, 32:
	default:
		return "", fmt.Errorf("unsupported slider captcha AES key length %d (expected 16, 24 or 32 bytes)", len(key))
	}
	ivText, err := nwafuRandomChars(aes.BlockSize)
	if err != nil {
		return "", err
	}
	prefix, err := nwafuRandomChars(nwafuSliderRandomPrefixLen)
	if err != nil {
		return "", err
	}
	plain := make([]byte, 0, len(prefix)+len(payload))
	plain = append(plain, prefix...)
	plain = append(plain, payload...)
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
	cipher.NewCBCEncrypter(block, []byte(ivText)).CryptBlocks(out, padded)
	return base64.StdEncoding.EncodeToString(out), nil
}

func nwafuSliderDilate(mask []bool, w, h, iterations int) []bool {
	current := mask
	for i := 0; i < iterations; i++ {
		next := make([]bool, len(current))
		copy(next, current)
		for y := 0; y < h; y++ {
			y0 := y - 1
			if y0 < 0 {
				y0 = 0
			}
			y1 := y + 1
			if y1 >= h {
				y1 = h - 1
			}
			for x := 0; x < w; x++ {
				if current[y*w+x] {
					continue
				}
				x0 := x - 1
				if x0 < 0 {
					x0 = 0
				}
				x1 := x + 1
				if x1 >= w {
					x1 = w - 1
				}
			neighbors:
				for yy := y0; yy <= y1; yy++ {
					for xx := x0; xx <= x1; xx++ {
						if current[yy*w+xx] {
							next[y*w+x] = true
							break neighbors
						}
					}
				}
			}
		}
		current = next
	}
	return current
}

// nwafuDetectSliderTarget locates the jigsaw hole in one slider challenge.
//
// The piece outline comes from smallImage's alpha channel. smallImage and
// bigImage share the same natural vertical coordinate system (the alpha
// piece's top edge equals the hole's top edge), so only the horizontal offset
// is searched. For each candidate x the score is mean luminance (min of R/G/B)
// on the piece outline minus the mean luminance of a ring 2-4 px outside it.
// The white outline around the hole dominates the score.
func nwafuDetectSliderTarget(bigImage, smallImage []byte) (*nwafuSliderTarget, error) {
	big, err := nwafuDecodeSliderImage("bigImage", bigImage, "jpeg")
	if err != nil {
		return nil, err
	}
	small, err := nwafuDecodeSliderImage("smallImage", smallImage, "png")
	if err != nil {
		return nil, err
	}
	bb := big.Bounds()
	sb := small.Bounds()
	bw, bh := bb.Dx(), bb.Dy()
	sw, sh := sb.Dx(), sb.Dy()
	if bw < 100 || bh < 60 {
		return nil, fmt.Errorf("slider captcha bigImage is unexpectedly small (%dx%d)", bw, bh)
	}
	if sw < 20 || sh < 20 {
		return nil, fmt.Errorf("slider captcha smallImage is unexpectedly small (%dx%d)", sw, sh)
	}
	diff := bh - sh
	if diff < 0 {
		diff = -diff
	}
	if diff > 4 {
		return nil, fmt.Errorf("slider captcha big/small heights differ unexpectedly (%d vs %d)", bh, sh)
	}

	mask := make([]bool, sw*sh)
	minX, maxX := sw, 0
	minY, maxY := sh, 0
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			_, _, _, a := small.At(sb.Min.X+x, sb.Min.Y+y).RGBA()
			if uint8(a>>8) > 128 {
				mask[y*sw+x] = true
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if minX > maxX || minY > maxY {
		return nil, fmt.Errorf("slider captcha smallImage has no opaque piece")
	}
	pieceW := maxX - minX + 1
	pieceH := maxY - minY + 1
	if pieceW < 16 || pieceH < 16 {
		return nil, fmt.Errorf("slider captcha piece is unexpectedly small (%dx%d)", pieceW, pieceH)
	}
	if pieceW+minX > sw || pieceH+minY > sh {
		return nil, fmt.Errorf("slider captcha piece exceeds its image")
	}

	// Boundary of the opaque piece (4-neighbourhood), relative to the piece bbox.
	type point struct{ x, y int }
	boundary := make([]point, 0, 2*(pieceW+pieceH)+16)
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			if !mask[y*sw+x] {
				continue
			}
			edge := x == 0 || y == 0 || x+1 >= sw || y+1 >= sh ||
				!mask[y*sw+x-1] || !mask[y*sw+x+1] ||
				!mask[(y-1)*sw+x] || !mask[(y+1)*sw+x]
			if edge {
				boundary = append(boundary, point{x - minX, y - minY})
			}
		}
	}
	if len(boundary) == 0 {
		return nil, fmt.Errorf("slider captcha piece outline is empty")
	}

	// Ring 2-4 px outside the piece; it measures the local photo brightness
	// right behind the white stroke so bright photos do not attract matches.
	near := nwafuSliderDilate(mask, sw, sh, 1)
	far := nwafuSliderDilate(mask, sw, sh, 4)
	ring := make([]point, 0, len(boundary)*2)
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			if far[y*sw+x] && !near[y*sw+x] {
				ring = append(ring, point{x - minX, y - minY})
			}
		}
	}
	if len(ring) == 0 {
		return nil, fmt.Errorf("slider captcha outside ring is empty")
	}

	// Precompute the min(R,G,B) luminance of the background once.
	lum := make([]uint8, bw*bh)
	for y := 0; y < bh; y++ {
		for x := 0; x < bw; x++ {
			r, g, b, _ := big.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			m := uint8(r >> 8)
			if g8 := uint8(g >> 8); g8 < m {
				m = g8
			}
			if b8 := uint8(b >> 8); b8 < m {
				m = b8
			}
			lum[y*bw+x] = m
		}
	}
	lumAt := func(x, y int) uint8 { return lum[y*bw+x] }

	if bw < pieceW {
		return nil, fmt.Errorf("slider captcha hole could not be located: piece is wider than bigImage")
	}

	// Precompute the ring mean for every candidate x (y is fixed by the piece).
	ringMean := make([]float64, bw)
	ringValid := make([]bool, bw)
	for ox := 0; ox <= bw-pieceW; ox++ {
		var sum float64
		count := 0
		for _, p := range ring {
			yy := minY + p.y
			xx := ox + p.x
			if yy >= 0 && yy < bh && xx >= 0 && xx < bw {
				sum += float64(lumAt(xx, yy))
				count++
			}
		}
		if count*10 >= len(ring)*7 {
			ringValid[ox] = true
			ringMean[ox] = sum / float64(count)
		}
	}

	bestScore := math.Inf(-1)
	bestX := -1
	for ox := 0; ox <= bw-pieceW; ox++ {
		if !ringValid[ox] {
			continue
		}
		var sum float64
		count := 0
		for _, p := range boundary {
			yy := minY + p.y
			xx := ox + p.x
			if yy >= 0 && yy < bh && xx >= 0 && xx < bw {
				sum += float64(lumAt(xx, yy))
				count++
			}
		}
		if count*10 < len(boundary)*7 {
			continue
		}
		score := sum/float64(count) - ringMean[ox]
		if score > bestScore {
			bestScore = score
			bestX = ox
		}
	}
	if bestX < 0 {
		return nil, fmt.Errorf("slider captcha hole could not be located")
	}
	moveLength := float64(bestX) * float64(nwafuSliderCanvasWidth) / float64(bw)
	return &nwafuSliderTarget{
		X:           bestX,
		Y:           minY,
		BigWidth:    bw,
		BigHeight:   bh,
		SmallWidth:  sw,
		SmallHeight: sh,
		PieceWidth:  pieceW,
		PieceHeight: pieceH,
		Score:       bestScore,
		MoveLength:  moveLength,
	}, nil
}

// nwafuSliderRNG is a small buffered OS-random source used for track jitter.
type nwafuSliderRNG struct {
	buf [32]byte
	pos int
}

func (r *nwafuSliderRNG) nextUint64() (uint64, error) {
	if r.pos+8 > len(r.buf) {
		if _, err := rand.Read(r.buf[:]); err != nil {
			return 0, fmt.Errorf("OS randomness unavailable: %w", err)
		}
		r.pos = 0
	}
	v := binary.LittleEndian.Uint64(r.buf[r.pos : r.pos+8])
	r.pos += 8
	return v, nil
}

// nwafuSliderRangeInt returns a uniform integer in lo..=hi.
func (r *nwafuSliderRNG) rangeInt(lo, hi int) (int, error) {
	span := uint64(hi - lo + 1)
	v, err := r.nextUint64()
	if err != nil {
		return 0, err
	}
	return lo + int(v%span), nil
}

// jitter returns a uniform float in [-span, +span].
func (r *nwafuSliderRNG) jitter(span float64) (float64, error) {
	v, err := r.nextUint64()
	if err != nil {
		return 0, err
	}
	unit := float64(v>>11) / float64(uint64(1)<<53)
	return (unit*2.0 - 1.0) * span, nil
}

// nwafuGenerateSliderTrack builds a plausible, monotonic drag trajectory for
// moveLength: 19-22 samples over a smoothstep curve with +/-0.4% jitter, small
// vertical wobble (-1/0/1), a long final pause (400-700 ms) and a float final
// a equal to moveLength. Intermediate a values are integers and are monotonic
// in [0, moveLength].
func nwafuGenerateSliderTrack(moveLength float64) (*nwafuSliderPayload, error) {
	if math.IsNaN(moveLength) || math.IsInf(moveLength, 0) || moveLength < 0 {
		return nil, fmt.Errorf("invalid slider move length %v", moveLength)
	}
	rng := &nwafuSliderRNG{}
	sampleCount, err := rng.rangeInt(19, 22)
	if err != nil {
		return nil, err
	}
	tracks := make([]nwafuTrackPoint, 0, sampleCount)
	previousX := int64(0)
	for index := 1; index <= sampleCount; index++ {
		progress := float64(index) / float64(sampleCount)
		eased := progress * progress * (3.0 - 2.0*progress)
		var x int64
		var serialized any
		if index < sampleCount {
			jitter, err := rng.jitter(0.004)
			if err != nil {
				return nil, err
			}
			eased += jitter
			fx := math.Round(moveLength * eased)
			if fx < float64(previousX) {
				fx = float64(previousX)
			}
			if fx > moveLength {
				fx = moveLength
			}
			x = int64(fx)
			serialized = x
		} else {
			x = int64(math.Round(moveLength))
			serialized = nwafuJSONFloat(moveLength)
		}
		var interval int
		switch {
		case index <= 2:
			interval, err = rng.rangeInt(45, 85)
		case index == sampleCount:
			interval, err = rng.rangeInt(400, 700)
		case index >= sampleCount-2:
			interval, err = rng.rangeInt(70, 160)
		default:
			interval, err = rng.rangeInt(28, 38)
		}
		if err != nil {
			return nil, err
		}
		vertical := 0
		if index != sampleCount {
			roll, err := rng.rangeInt(0, 4)
			if err != nil {
				return nil, err
			}
			switch roll {
			case 0:
				vertical = -1
			case 4:
				vertical = 1
			}
		}
		tracks = append(tracks, nwafuTrackPoint{A: serialized, B: vertical, C: int64(interval)})
		previousX = x
	}
	return &nwafuSliderPayload{
		CanvasLength: nwafuSliderCanvasWidth,
		MoveLength:   nwafuJSONFloat(moveLength),
		Tracks:       tracks,
	}, nil
}

// nwafuSolveSliderChallenge detects the hole, generates the track, derives the
// safeSecure key from smallImage, encrypts the exact payload into sign, and
// reports how long the caller should wait before posting (sum of c).
func nwafuSolveSliderChallenge(challenge *nwafuSliderChallenge) (*nwafuSliderSolution, error) {
	if challenge == nil {
		return nil, fmt.Errorf("slider captcha challenge is nil")
	}
	big, err := nwafuDecodeSliderB64("bigImage", challenge.BigImage)
	if err != nil {
		return nil, err
	}
	small, err := nwafuDecodeSliderB64("smallImage", challenge.SmallImage)
	if err != nil {
		return nil, err
	}
	target, err := nwafuDetectSliderTarget(big, small)
	if err != nil {
		return nil, fmt.Errorf("locate NWAFU slider captcha hole (tagWidth %d): %w", challenge.TagWidth, err)
	}
	payload, err := nwafuGenerateSliderTrack(target.MoveLength)
	if err != nil {
		return nil, fmt.Errorf("generate slider track: %w", err)
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("serialize slider captcha payload: %w", err)
	}
	key, err := nwafuSliderSafeSecureKey(small)
	if err != nil {
		return nil, err
	}
	sign, err := nwafuEncryptSliderSign(string(payloadJSON), key)
	if err != nil {
		return nil, fmt.Errorf("sign slider captcha payload: %w", err)
	}
	var waitMS int64
	for _, p := range payload.Tracks {
		waitMS += p.C
	}
	return &nwafuSliderSolution{
		Target:      *target,
		Payload:     payload,
		PayloadJSON: string(payloadJSON),
		Sign:        sign,
		WaitMS:      waitMS,
	}, nil
}
