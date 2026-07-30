package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// A minimal, dependency-free WebSocket client good for exactly one thing:
// a single request/response round trip against the printer's own local
// WebSocket API (the same one index.html talks to from the browser). No
// framing generality beyond what that protocol actually uses (single text
// frames, no fragmentation, no compression extensions).

const (
	printerWSHost = "127.0.0.1:18188"
	printerWSPath = "/"
	wsGUID        = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsTimeout     = 3 * time.Second
)

// printerStatus is what /api/status hands back to callers (real JSON
// numbers, so a Home Assistant RESTful sensor or similar can consume it
// directly). The printer's own WS API returns every numeric field as a
// quoted JSON string instead (e.g. "curSliceLayer":"0", not 0) - confirmed
// against a real GET_PRINT_STATUS response - so UnmarshalJSON below adapts
// that on the way in; marshaling back out uses the default (real numbers).
type printerStatus struct {
	PrintStatus     string `json:"printStatus"`
	Filename        string `json:"filename"`
	CurSliceLayer   int    `json:"curSliceLayer"`
	SliceLayerCount int    `json:"sliceLayerCount"`
	PrintRemainTime int    `json:"printRemainTime"`

	// EstimatedPrintTimeSeconds is populated locally by handleStatus (not
	// part of the printer's own WS response, so UnmarshalJSON below never
	// touches it) - a rough estimate computed straight from the loaded
	// .cxdlp file's own header, only while nothing's actively printing.
	EstimatedPrintTimeSeconds int `json:"estimatedPrintTimeSeconds,omitempty"`
}

func (s *printerStatus) UnmarshalJSON(data []byte) error {
	var wire struct {
		PrintStatus     string `json:"printStatus"`
		Filename        string `json:"filename"`
		CurSliceLayer   string `json:"curSliceLayer"`
		SliceLayerCount string `json:"sliceLayerCount"`
		PrintRemainTime string `json:"printRemainTime"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}

	s.PrintStatus = wire.PrintStatus
	s.Filename = wire.Filename

	var err error
	if s.CurSliceLayer, err = atoiOrZero(wire.CurSliceLayer); err != nil {
		return fmt.Errorf("curSliceLayer: %w", err)
	}
	if s.SliceLayerCount, err = atoiOrZero(wire.SliceLayerCount); err != nil {
		return fmt.Errorf("sliceLayerCount: %w", err)
	}
	if s.PrintRemainTime, err = atoiOrZero(wire.PrintRemainTime); err != nil {
		return fmt.Errorf("printRemainTime: %w", err)
	}
	return nil
}

func atoiOrZero(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	return strconv.Atoi(s)
}

func isActivePrintStatus(status string) bool {
	return status == "PRINT_PROCESSING" || status == "PRINT_PAUSE"
}

// isActivePrintFile reports whether filename is the one currently feeding
// an active print. Any failure to reach the printer's status is treated as
// "not active" (fail open) - callers that need the opposite failure mode
// for a different reason (like handleLoadFile) query status directly.
func isActivePrintFile(filename string) bool {
	status, err := queryPrintStatus()
	if err != nil {
		return false
	}
	return isActivePrintStatus(status.PrintStatus) && status.Filename == filename
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := queryPrintStatus()
	if err != nil {
		writeJSONError(w, 502, "could not reach printer status: "+err.Error())
		return
	}

	if !isActivePrintStatus(status.PrintStatus) {
		// Best-effort: an estimate is a nice-to-have, not worth failing the
		// whole status response over if the loaded file can't be parsed.
		if est, err := estimateLoadedFilePrintTime(); err == nil {
			status.EstimatedPrintTimeSeconds = est
		}
	}

	writeJSON(w, status)
}

func queryPrintStatus() (*printerStatus, error) {
	conn, err := wsDialAndHandshake(printerWSHost, printerWSPath)
	if err != nil {
		return nil, fmt.Errorf("connecting to printer websocket: %w", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(wsTimeout))

	token, err := desToken(currentPrinterPassword())
	if err != nil {
		return nil, fmt.Errorf("computing auth token: %w", err)
	}

	reqBytes, err := json.Marshal(struct {
		Cmd   string `json:"cmd"`
		Token string `json:"token"`
	}{Cmd: "GET_PRINT_STATUS", Token: token})
	if err != nil {
		return nil, err
	}

	if err := wsWriteText(conn, reqBytes); err != nil {
		return nil, fmt.Errorf("sending status request: %w", err)
	}

	// The printer's WS may interleave other pushed messages; read a handful
	// of frames looking specifically for the GET_PRINT_STATUS response.
	const maxFramesToScan = 5
	for i := 0; i < maxFramesToScan; i++ {
		payload, err := wsReadTextFrame(conn)
		if err != nil {
			return nil, fmt.Errorf("reading status response: %w", err)
		}

		status, ok, err := parseStatusPayload(payload)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue // some other pushed message - keep scanning
		}
		return status, nil
	}

	return nil, errors.New("no GET_PRINT_STATUS response received")
}

// parseStatusPayload interprets a single WS frame payload. ok is false for
// any message that isn't a GET_PRINT_STATUS response (the printer's WS
// interleaves other pushed messages, which callers should just skip).
func parseStatusPayload(payload []byte) (status *printerStatus, ok bool, err error) {
	var probe struct {
		Cmd string `json:"cmd"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil || probe.Cmd != "GET_PRINT_STATUS" {
		return nil, false, nil
	}

	var s printerStatus
	if err := json.Unmarshal(payload, &s); err != nil {
		return nil, true, fmt.Errorf("parsing status response: %w (raw: %s)", err, payload)
	}

	// The printer answers with a normal GET_PRINT_STATUS response even when
	// the token is wrong, just with printStatus set to this - the one
	// reliable signal that the configured password doesn't match. Note this
	// is specifically about the password halot-server has stored for its
	// own WS calls (/api/config) - it's a separate connection from whatever
	// the browser is using directly, which has its own independent check.
	if s.PrintStatus == "TOKEN_ERROR" {
		return nil, true, errors.New("printer rejected the auth token (TOKEN_ERROR) - reconnect with the correct password in the web UI to fix this automatically")
	}

	return &s, true, nil
}

// wsDialAndHandshake opens a TCP connection to addr and performs the RFC
// 6455 opening handshake for the given path, returning the live connection
// ready for framed reads/writes.
func wsDialAndHandshake(addr, path string) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", addr, wsTimeout)
	if err != nil {
		return nil, err
	}
	conn.SetDeadline(time.Now().Add(wsTimeout))

	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)

	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"

	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		return nil, err
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return nil, fmt.Errorf("unexpected handshake status: %s", resp.Status)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != wsAcceptKey(key) {
		conn.Close()
		return nil, errors.New("Sec-WebSocket-Accept mismatch")
	}

	// http.ReadResponse's bufio.Reader may have buffered bytes belonging to
	// the first WS frame if the server replied fast - don't drop them.
	if br.Buffered() > 0 {
		pending := make([]byte, br.Buffered())
		if _, err := io.ReadFull(br, pending); err != nil {
			conn.Close()
			return nil, err
		}
		return &bufferedConn{Conn: conn, pending: pending}, nil
	}

	return conn, nil
}

func wsAcceptKey(key string) string {
	h := sha1.New()
	h.Write([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// bufferedConn replays bytes buffered during the handshake read before
// falling through to the underlying connection.
type bufferedConn struct {
	net.Conn
	pending []byte
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	if len(b.pending) > 0 {
		n := copy(p, b.pending)
		b.pending = b.pending[n:]
		return n, nil
	}
	return b.Conn.Read(p)
}

// wsWriteText sends a single unfragmented text frame. Client-to-server
// frames must be masked per RFC 6455.
func wsWriteText(conn net.Conn, payload []byte) error {
	_, err := conn.Write(encodeTextFrame(payload))
	return err
}

func encodeTextFrame(payload []byte) []byte {
	const finAndText = 0x80 | 0x1
	const maskBit = 0x80

	var header []byte
	header = append(header, finAndText)

	length := len(payload)
	switch {
	case length <= 125:
		header = append(header, maskBit|byte(length))
	case length <= 0xFFFF:
		lenBuf := make([]byte, 2)
		binary.BigEndian.PutUint16(lenBuf, uint16(length))
		header = append(header, maskBit|126)
		header = append(header, lenBuf...)
	default:
		lenBuf := make([]byte, 8)
		binary.BigEndian.PutUint64(lenBuf, uint64(length))
		header = append(header, maskBit|127)
		header = append(header, lenBuf...)
	}

	maskKey := make([]byte, 4)
	rand.Read(maskKey)
	header = append(header, maskKey...)

	masked := make([]byte, length)
	for i := 0; i < length; i++ {
		masked[i] = payload[i] ^ maskKey[i%4]
	}

	return append(header, masked...)
}

// wsReadTextFrame reads a single frame and returns its payload. Server-to-
// client frames are never masked per spec.
func wsReadTextFrame(conn net.Conn) ([]byte, error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn, header); err != nil {
		return nil, err
	}

	opcode := header[0] & 0x0F
	masked := header[1]&0x80 != 0
	length := uint64(header[1] & 0x7F)

	switch length {
	case 126:
		ext := make([]byte, 2)
		if _, err := io.ReadFull(conn, ext); err != nil {
			return nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext))
	case 127:
		ext := make([]byte, 8)
		if _, err := io.ReadFull(conn, ext); err != nil {
			return nil, err
		}
		length = binary.BigEndian.Uint64(ext)
	}

	var maskKey []byte
	if masked {
		maskKey = make([]byte, 4)
		if _, err := io.ReadFull(conn, maskKey); err != nil {
			return nil, err
		}
	}

	payload := make([]byte, length)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}

	if opcode != 0x1 {
		return nil, fmt.Errorf("unexpected websocket opcode: %d", opcode)
	}

	return payload, nil
}
