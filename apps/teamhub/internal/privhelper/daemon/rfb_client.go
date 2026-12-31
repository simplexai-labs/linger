package daemon

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

const (
	rfbSecNone    = 1
	rfbSecAppleDH = 30

	rfbMsgFramebufferUpdate = 0
	rfbMsgSetColourMap      = 1
	rfbMsgBell              = 2
	rfbMsgServerCutText     = 3

	rfbEncRaw      = 0
	rfbEncCopyRect = 1

	rfbJPEGQuality = 72
	rfbMaxFBWidth  = 8192
	rfbMaxFBHeight = 8192
)

var (
	// ErrRFBAuthFailed reports rejected credentials during local Screen Sharing auth.
	ErrRFBAuthFailed = errors.New("RFB authentication failed")
	// ErrRFBNonLoopback rejects any attempt to connect to a non-loopback RFB host.
	ErrRFBNonLoopback = errors.New("RFB bridge strictly permits 127.0.0.1 loopback connections only")
)

// RFBClient is a minimal, strictly loopback-only RFB 3.8 client for macOS
// Phase B-2A on-demand bridging to 127.0.0.1:5900 (screensharingd).
type RFBClient struct {
	conn net.Conn

	writeMu sync.Mutex
	fbW     int
	fbH     int
	fb      *image.RGBA

	closed chan struct{}
	once   sync.Once
}

// ValidateLoopbackRFBAddr ensures addr targets 127.0.0.1 exclusively.
func ValidateLoopbackRFBAddr(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || port == "" {
		return fmt.Errorf("%w: invalid address %q", ErrRFBNonLoopback, addr)
	}
	if host != "127.0.0.1" {
		return fmt.Errorf("%w: got host %q", ErrRFBNonLoopback, host)
	}
	return nil
}

// DialRFB connects strictly to 127.0.0.1:<port>, performs RFB 3.8 security
// authentication (Apple Diffie-Hellman type 30, or None type 1 for local tests),
// negotiates 32-bit RGBX Raw+CopyRect pixel format, and returns an active client.
// Plaintext username/password slices are never stored and are cleared by caller.
func DialRFB(ctx context.Context, addr string, username, password []byte) (*RFBClient, error) {
	if err := ValidateLoopbackRFBAddr(addr); err != nil {
		return nil, err
	}
	var dialer net.Dialer
	dialer.Timeout = 5 * time.Second
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial local RFB %s: %w", addr, err)
	}
	success := false
	defer func() {
		if !success {
			_ = conn.Close()
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return nil, err
	}

	// 1. ProtocolVersion handshake.
	var verBuf [12]byte
	if _, err := io.ReadFull(conn, verBuf[:]); err != nil {
		return nil, fmt.Errorf("read RFB server version: %w", err)
	}
	if !bytes.HasPrefix(verBuf[:], []byte("RFB ")) {
		return nil, errors.New("not an RFB server")
	}
	if _, err := conn.Write([]byte("RFB 003.008\n")); err != nil {
		return nil, fmt.Errorf("write RFB client version: %w", err)
	}

	// 2. Security types list.
	var countBuf [1]byte
	if _, err := io.ReadFull(conn, countBuf[:]); err != nil {
		return nil, fmt.Errorf("read RFB security type count: %w", err)
	}
	if countBuf[0] == 0 {
		reason, _ := readRFBString(conn, 1024)
		return nil, fmt.Errorf("RFB server refused connection: %s", reason)
	}
	secTypes := make([]byte, countBuf[0])
	if _, err := io.ReadFull(conn, secTypes); err != nil {
		return nil, fmt.Errorf("read RFB security types: %w", err)
	}

	chosen := chooseRFBSecurityType(secTypes, len(username) > 0 || len(password) > 0)
	if chosen == 0 {
		return nil, fmt.Errorf("RFB server offers no supported security type (%v)", secTypes)
	}
	if _, err := conn.Write([]byte{chosen}); err != nil {
		return nil, fmt.Errorf("select RFB security type: %w", err)
	}

	switch chosen {
	case rfbSecAppleDH:
		if err := performAppleDHAuth(conn, username, password); err != nil {
			return nil, err
		}
	case rfbSecNone:
		// No challenge bytes before SecurityResult in RFB 3.8.
	default:
		return nil, fmt.Errorf("unsupported RFB security type %d", chosen)
	}

	// 3. SecurityResult (4-byte uint32 BE: 0 = OK).
	var secResult [4]byte
	if _, err := io.ReadFull(conn, secResult[:]); err != nil {
		return nil, fmt.Errorf("read RFB security result: %w", err)
	}
	if binary.BigEndian.Uint32(secResult[:]) != 0 {
		_, _ = readRFBString(conn, 1024)
		return nil, ErrRFBAuthFailed
	}

	// 4. ClientInit (shared = 1) + ServerInit.
	if _, err := conn.Write([]byte{1}); err != nil {
		return nil, fmt.Errorf("write RFB ClientInit: %w", err)
	}
	var serverInit [24]byte
	if _, err := io.ReadFull(conn, serverInit[:]); err != nil {
		return nil, fmt.Errorf("read RFB ServerInit: %w", err)
	}
	fbW := int(binary.BigEndian.Uint16(serverInit[0:2]))
	fbH := int(binary.BigEndian.Uint16(serverInit[2:4]))
	nameLen := int(binary.BigEndian.Uint32(serverInit[20:24]))
	if fbW <= 0 || fbH <= 0 || fbW > rfbMaxFBWidth || fbH > rfbMaxFBHeight {
		return nil, fmt.Errorf("invalid RFB framebuffer dimensions %dx%d", fbW, fbH)
	}
	if nameLen > 0 && nameLen <= 4096 {
		if _, err := io.CopyN(io.Discard, conn, int64(nameLen)); err != nil {
			return nil, fmt.Errorf("skip RFB desktop name: %w", err)
		}
	}

	client := &RFBClient{
		conn:   conn,
		fbW:    fbW,
		fbH:    fbH,
		fb:     image.NewRGBA(image.Rect(0, 0, fbW, fbH)),
		closed: make(chan struct{}),
	}

	// 5. Configure 32-bit RGBX little-endian pixel format and Raw+CopyRect encodings.
	if err := client.setPixelFormatAndEncodings(); err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	success = true
	return client, nil
}

func chooseRFBSecurityType(types []byte, hasCreds bool) byte {
	hasAppleDH := false
	hasNone := false
	for _, t := range types {
		if t == rfbSecAppleDH {
			hasAppleDH = true
		}
		if t == rfbSecNone {
			hasNone = true
		}
	}
	if hasAppleDH {
		return rfbSecAppleDH
	}
	if hasNone && !hasCreds {
		return rfbSecNone
	}
	if hasNone {
		return rfbSecNone
	}
	return 0
}

// performAppleDHAuth implements Apple Remote Desktop / macOS Screen Sharing
// Diffie-Hellman (Security Type 30) authentication with immediate memory zeroing.
func performAppleDHAuth(conn net.Conn, username, password []byte) error {
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return fmt.Errorf("read Apple DH header: %w", err)
	}
	gen := binary.BigEndian.Uint16(hdr[0:2])
	keyLen := int(binary.BigEndian.Uint16(hdr[2:4]))
	if keyLen < 64 || keyLen > 1024 {
		return fmt.Errorf("unexpected Apple DH key length %d", keyLen)
	}
	primeBytes := make([]byte, keyLen)
	serverPubBytes := make([]byte, keyLen)
	if _, err := io.ReadFull(conn, primeBytes); err != nil {
		return fmt.Errorf("read Apple DH prime: %w", err)
	}
	if _, err := io.ReadFull(conn, serverPubBytes); err != nil {
		return fmt.Errorf("read Apple DH server pubkey: %w", err)
	}

	privBytes := make([]byte, keyLen)
	if _, err := rand.Read(privBytes); err != nil {
		return err
	}
	defer clear(privBytes)

	g := new(big.Int).SetUint64(uint64(gen))
	p := new(big.Int).SetBytes(primeBytes)
	bPub := new(big.Int).SetBytes(serverPubBytes)
	aPriv := new(big.Int).SetBytes(privBytes)
	if p.Sign() <= 0 {
		return errors.New("invalid Apple DH prime")
	}

	// Client public key A = g^a mod p, shared secret S = B^a mod p.
	aPub := new(big.Int).Exp(g, aPriv, p)
	shared := new(big.Int).Exp(bPub, aPriv, p)

	sharedBytes := padBigInt(shared, keyLen)
	defer clear(sharedBytes)
	aesKey := md5.Sum(sharedBytes)
	defer clear(aesKey[:])

	// ARD Type 30 plaintext block: 64-byte NUL-padded username + 64-byte NUL-padded password.
	plain := make([]byte, 128)
	defer clear(plain)
	copy(plain[:64], username[:min(len(username), 63)])
	copy(plain[64:128], password[:min(len(password), 63)])

	block, err := aes.NewCipher(aesKey[:])
	if err != nil {
		return err
	}
	ciphertext := make([]byte, 128)
	for off := 0; off < 128; off += aes.BlockSize {
		block.Encrypt(ciphertext[off:off+aes.BlockSize], plain[off:off+aes.BlockSize])
	}
	clientPubBytes := padBigInt(aPub, keyLen)

	out := make([]byte, 0, 128+keyLen)
	out = append(out, ciphertext...)
	out = append(out, clientPubBytes...)
	if _, err := conn.Write(out); err != nil {
		return fmt.Errorf("write Apple DH response: %w", err)
	}
	return nil
}

func padBigInt(v *big.Int, width int) []byte {
	raw := v.Bytes()
	if len(raw) >= width {
		return raw[len(raw)-width:]
	}
	out := make([]byte, width)
	copy(out[width-len(raw):], raw)
	return out
}

func readRFBString(r io.Reader, maxLen int) (string, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return "", err
	}
	n := int(binary.BigEndian.Uint32(lenBuf[:]))
	if n <= 0 || n > maxLen {
		return "", nil
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

func (c *RFBClient) setPixelFormatAndEncodings() error {
	// SetPixelFormat (msg 0): 32bpp, depth 24, little-endian, true-color, R@0 G@8 B@16.
	pf := [20]byte{
		0, 0, 0, 0, // msg=0, padding
		32, 24, 0, 1, // bpp=32, depth=24, bigEndian=0, trueColor=1
		0, 255, 0, 255, 0, 255, // redMax=255, greenMax=255, blueMax=255
		0, 8, 16, // redShift=0, greenShift=8, blueShift=16
		0, 0, 0, // padding
	}
	if _, err := c.conn.Write(pf[:]); err != nil {
		return err
	}
	// SetEncodings (msg 2): Raw (0), CopyRect (1).
	var enc [12]byte
	enc[0] = 2
	binary.BigEndian.PutUint16(enc[2:4], 2)
	binary.BigEndian.PutUint32(enc[4:8], rfbEncRaw)
	binary.BigEndian.PutUint32(enc[8:12], rfbEncCopyRect)
	_, err := c.conn.Write(enc[:])
	return err
}

// Dimensions returns the framebuffer logical width and height.
func (c *RFBClient) Dimensions() (int, int) {
	return c.fbW, c.fbH
}

// Close closes the underlying loopback RFB TCP socket immediately.
func (c *RFBClient) Close() error {
	var err error
	c.once.Do(func() {
		close(c.closed)
		err = c.conn.Close()
	})
	return err
}

// RequestFramebufferUpdate asks the RFB server for a full or incremental update.
func (c *RFBClient) RequestFramebufferUpdate(incremental bool) error {
	var req [10]byte
	req[0] = 3
	if incremental {
		req[1] = 1
	}
	binary.BigEndian.PutUint16(req[6:8], uint16(c.fbW))
	binary.BigEndian.PutUint16(req[8:10], uint16(c.fbH))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := c.conn.Write(req[:])
	return err
}

// ReadNextFrameJPEG blocks until the next FramebufferUpdate arrives, updates the
// in-memory RGBA framebuffer, and returns an encoded JPEG byte slice.
func (c *RFBClient) ReadNextFrameJPEG() ([]byte, error) {
	for {
		var msgType [1]byte
		if _, err := io.ReadFull(c.conn, msgType[:]); err != nil {
			return nil, err
		}
		switch msgType[0] {
		case rfbMsgFramebufferUpdate:
			var hdr [3]byte
			if _, err := io.ReadFull(c.conn, hdr[:]); err != nil {
				return nil, err
			}
			rectCount := int(binary.BigEndian.Uint16(hdr[1:3]))
			for i := 0; i < rectCount; i++ {
				if err := c.readRect(); err != nil {
					return nil, err
				}
			}
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, c.fb, &jpeg.Options{Quality: rfbJPEGQuality}); err != nil {
				return nil, err
			}
			return buf.Bytes(), nil
		case rfbMsgSetColourMap:
			var cm [5]byte
			if _, err := io.ReadFull(c.conn, cm[:]); err != nil {
				return nil, err
			}
			n := int(binary.BigEndian.Uint16(cm[3:5]))
			if _, err := io.CopyN(io.Discard, c.conn, int64(n)*6); err != nil {
				return nil, err
			}
		case rfbMsgBell:
			// No payload.
		case rfbMsgServerCutText:
			var ct [7]byte
			if _, err := io.ReadFull(c.conn, ct[:]); err != nil {
				return nil, err
			}
			n := int64(binary.BigEndian.Uint32(ct[3:7]))
			if n > 0 && n <= 16<<20 {
				if _, err := io.CopyN(io.Discard, c.conn, n); err != nil {
					return nil, err
				}
			}
		default:
			return nil, fmt.Errorf("unexpected RFB server message %d", msgType[0])
		}
	}
}

func (c *RFBClient) readRect() error {
	var rh [12]byte
	if _, err := io.ReadFull(c.conn, rh[:]); err != nil {
		return err
	}
	rx := int(binary.BigEndian.Uint16(rh[0:2]))
	ry := int(binary.BigEndian.Uint16(rh[2:4]))
	rw := int(binary.BigEndian.Uint16(rh[4:6]))
	rhVal := int(binary.BigEndian.Uint16(rh[6:8]))
	enc := int32(binary.BigEndian.Uint32(rh[8:12]))

	switch enc {
	case rfbEncRaw:
		rowBytes := rw * 4
		row := make([]byte, rowBytes)
		for y := 0; y < rhVal; y++ {
			if _, err := io.ReadFull(c.conn, row); err != nil {
				return err
			}
			dy := ry + y
			if dy < 0 || dy >= c.fbH {
				continue
			}
			for x := 0; x < rw; x++ {
				dx := rx + x
				if dx < 0 || dx >= c.fbW {
					continue
				}
				srcOff := x * 4
				dstOff := c.fb.PixOffset(dx, dy)
				c.fb.Pix[dstOff+0] = row[srcOff+0]
				c.fb.Pix[dstOff+1] = row[srcOff+1]
				c.fb.Pix[dstOff+2] = row[srcOff+2]
				c.fb.Pix[dstOff+3] = 0xFF
			}
		}
		return nil
	case rfbEncCopyRect:
		var src [4]byte
		if _, err := io.ReadFull(c.conn, src[:]); err != nil {
			return err
		}
		sx := int(binary.BigEndian.Uint16(src[0:2]))
		sy := int(binary.BigEndian.Uint16(src[2:4]))
		tmp := make([]byte, rw*rhVal*4)
		for y := 0; y < rhVal; y++ {
			if sy+y < 0 || sy+y >= c.fbH {
				continue
			}
			for x := 0; x < rw; x++ {
				if sx+x < 0 || sx+x >= c.fbW {
					continue
				}
				sOff := c.fb.PixOffset(sx+x, sy+y)
				tOff := (y*rw + x) * 4
				copy(tmp[tOff:tOff+4], c.fb.Pix[sOff:sOff+4])
			}
		}
		for y := 0; y < rhVal; y++ {
			if ry+y < 0 || ry+y >= c.fbH {
				continue
			}
			for x := 0; x < rw; x++ {
				if rx+x < 0 || rx+x >= c.fbW {
					continue
				}
				dOff := c.fb.PixOffset(rx+x, ry+y)
				tOff := (y*rw + x) * 4
				copy(c.fb.Pix[dOff:dOff+4], tmp[tOff:tOff+4])
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported RFB encoding %d", enc)
	}
}

// SendPointer translates a normalized pointer_event to RFB PointerEvent(s).
func (c *RFBClient) SendPointer(ev proto.PointerEvent) error {
	px := uint16(clampInt(int(ev.X*float64(c.fbW-1)+0.5), 0, c.fbW-1))
	py := uint16(clampInt(int(ev.Y*float64(c.fbH-1)+0.5), 0, c.fbH-1))

	writePtr := func(mask byte) error {
		var msg [6]byte
		msg[0] = 5
		msg[1] = mask
		binary.BigEndian.PutUint16(msg[2:4], px)
		binary.BigEndian.PutUint16(msg[4:6], py)
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := c.conn.Write(msg[:])
		return err
	}

	switch ev.Action {
	case "move":
		return writePtr(0)
	case "down":
		return writePtr(1)
	case "up":
		return writePtr(0)
	case "click":
		if err := writePtr(1); err != nil {
			return err
		}
		return writePtr(0)
	case "double_click":
		for range 2 {
			if err := writePtr(1); err != nil {
				return err
			}
			if err := writePtr(0); err != nil {
				return err
			}
		}
		return nil
	case "right_click":
		if err := writePtr(4); err != nil {
			return err
		}
		return writePtr(0)
	case "scroll":
		var mask byte
		switch {
		case ev.DeltaY < 0:
			mask = 1 << 3 // button 4 (scroll up)
		case ev.DeltaY > 0:
			mask = 1 << 4 // button 5 (scroll down)
		case ev.DeltaX < 0:
			mask = 1 << 5 // button 6 (scroll left)
		case ev.DeltaX > 0:
			mask = 1 << 6 // button 7 (scroll right)
		default:
			return nil
		}
		if err := writePtr(mask); err != nil {
			return err
		}
		return writePtr(0)
	default:
		return nil
	}
}

// SendKey translates a key_event into RFB KeyEvent messages.
func (c *RFBClient) SendKey(ev proto.KeyEvent) error {
	sym, ok := x11Keysym(ev.Key)
	if !ok {
		return nil
	}
	mods := make([]uint32, 0, len(ev.Modifiers))
	for _, m := range ev.Modifiers {
		if ms, ok := modifierKeysym(m); ok {
			mods = append(mods, ms)
		}
	}
	switch ev.Action {
	case "down":
		return c.writeKey(true, sym)
	case "up":
		return c.writeKey(false, sym)
	case "press":
		for _, ms := range mods {
			if err := c.writeKey(true, ms); err != nil {
				return err
			}
		}
		if err := c.writeKey(true, sym); err != nil {
			return err
		}
		if err := c.writeKey(false, sym); err != nil {
			return err
		}
		for i := len(mods) - 1; i >= 0; i-- {
			if err := c.writeKey(false, mods[i]); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

// SendText types UTF-8 text via RFB KeyEvents.
func (c *RFBClient) SendText(ev proto.TextInput) error {
	for _, r := range ev.Text {
		sym := runeToKeysym(r)
		if err := c.writeKey(true, sym); err != nil {
			return err
		}
		if err := c.writeKey(false, sym); err != nil {
			return err
		}
	}
	return nil
}

func (c *RFBClient) writeKey(down bool, keysym uint32) error {
	var msg [8]byte
	msg[0] = 4
	if down {
		msg[1] = 1
	}
	binary.BigEndian.PutUint32(msg[4:8], keysym)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := c.conn.Write(msg[:])
	return err
}

func modifierKeysym(mod string) (uint32, bool) {
	switch mod {
	case "shift":
		return 0xFFE1, true
	case "ctrl":
		return 0xFFE3, true
	case "alt":
		return 0xFFE9, true
	case "meta":
		return 0xFFEB, true
	default:
		return 0, false
	}
}

func x11Keysym(key string) (uint32, bool) {
	switch key {
	case "Enter", "Return":
		return 0xFF0D, true
	case "Escape":
		return 0xFF1B, true
	case "Backspace":
		return 0xFF08, true
	case "Tab":
		return 0xFF09, true
	case "Delete":
		return 0xFFFF, true
	case "ArrowLeft":
		return 0xFF51, true
	case "ArrowUp":
		return 0xFF52, true
	case "ArrowRight":
		return 0xFF53, true
	case "ArrowDown":
		return 0xFF54, true
	case "Home":
		return 0xFF50, true
	case "End":
		return 0xFF57, true
	case "PageUp":
		return 0xFF55, true
	case "PageDown":
		return 0xFF56, true
	case " ":
		return 0x0020, true
	}
	if utf8.RuneCountInString(key) == 1 {
		r, _ := utf8.DecodeRuneInString(key)
		return runeToKeysym(r), true
	}
	return 0, false
}

func runeToKeysym(r rune) uint32 {
	if r >= 0x20 && r <= 0x7E {
		return uint32(r)
	}
	if r == '\n' || r == '\r' {
		return 0xFF0D
	}
	if r == '\t' {
		return 0xFF09
	}
	return 0x01000000 | uint32(r)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
