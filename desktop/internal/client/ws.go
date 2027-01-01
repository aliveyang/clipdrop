package client

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xA
	maxWSMessageSize = 16 * 1024 * 1024
	wsWriteTimeout   = 10 * time.Second
)

var (
	ErrUnauthorized = errors.New("UNAUTHORIZED")
	wsGUID          = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

// WSConn is a minimal zero-dependency RFC 6455 client connection supporting
// custom upgrade headers (X-PC-Auth-Token), masked client frames, and binary/text payloads.
type WSConn struct {
	conn   net.Conn
	br     *bufio.Reader
	wmu    sync.Mutex
	closed bool
}

func DialWS(wsURL string, headers http.Header, timeout time.Duration) (*WSConn, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, err
	}
	host := u.Host
	isTLS := u.Scheme == "wss" || u.Scheme == "https"
	if _, _, splitErr := net.SplitHostPort(host); splitErr != nil {
		if isTLS {
			host = net.JoinHostPort(u.Hostname(), "443")
		} else {
			host = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	if isTLS {
		conn, err = tls.DialWithDialer(dialer, "tcp", host, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
	} else {
		conn, err = dialer.Dial("tcp", host)
	}
	if err != nil {
		return nil, err
	}
	if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}

	keyRaw := make([]byte, 16)
	_, _ = rand.Read(keyRaw)
	secKey := base64.StdEncoding.EncodeToString(keyRaw)

	pathQ := u.RequestURI()
	var req strings.Builder
	fmt.Fprintf(&req, "GET %s HTTP/1.1\r\n", pathQ)
	fmt.Fprintf(&req, "Host: %s\r\n", u.Host)
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	fmt.Fprintf(&req, "Sec-WebSocket-Key: %s\r\n", secKey)
	req.WriteString("Sec-WebSocket-Version: 13\r\n")
	for k, vals := range headers {
		for _, v := range vals {
			fmt.Fprintf(&req, "%s: %s\r\n", k, v)
		}
	}
	req.WriteString("\r\n")

	if _, err := conn.Write([]byte(req.String())); err != nil {
		_ = conn.Close()
		return nil, err
	}

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if strings.Contains(statusLine, " 403 ") {
		_ = conn.Close()
		return nil, ErrUnauthorized
	}
	if !strings.Contains(statusLine, " 101 ") {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected ws handshake status: %s", strings.TrimSpace(statusLine))
	}

	expectedAccept := computeAcceptKey(secKey)
	gotAccept := ""
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			break
		}
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
			name := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
			val := strings.TrimSpace(trimmed[idx+1:])
			if name == "sec-websocket-accept" {
				gotAccept = val
			}
		}
	}
	if gotAccept != expectedAccept {
		_ = conn.Close()
		return nil, fmt.Errorf("invalid Sec-WebSocket-Accept")
	}
	_ = conn.SetDeadline(time.Time{})
	return &WSConn{conn: conn, br: br}, nil
}

func (c *WSConn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(t)
}

func computeAcceptKey(secKey string) string {
	h := sha1.Sum([]byte(secKey + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

func (c *WSConn) WriteText(data []byte) error   { return c.writeFrame(wsOpText, data) }
func (c *WSConn) WriteBinary(data []byte) error { return c.writeFrame(wsOpBinary, data) }
func (c *WSConn) WritePong(data []byte) error   { return c.writeFrame(wsOpPong, data) }
func (c *WSConn) Close() error {
	// Set a short deadline before acquiring wmu so any in-flight Write unblocks promptly.
	_ = c.conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	_ = c.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	_ = c.writeFrameLocked(wsOpClose, nil)
	return c.conn.Close()
}

func (c *WSConn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.writeFrameLocked(opcode, payload)
}

func (c *WSConn) writeFrameLocked(opcode byte, payload []byte) error {
	if c.closed && opcode != wsOpClose {
		return net.ErrClosed
	}
	var hdr [14]byte
	hdr[0] = 0x80 | opcode // FIN=1
	n := len(payload)
	idx := 2
	switch {
	case n < 126:
		hdr[1] = 0x80 | byte(n) // MASK=1
	case n <= 0xFFFF:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	copy(hdr[idx:idx+4], mask[:])
	idx += 4

	frame := make([]byte, idx+n)
	copy(frame[:idx], hdr[:idx])
	for i := 0; i < n; i++ {
		frame[idx+i] = payload[i] ^ mask[i&3]
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	_, err := c.conn.Write(frame)
	return err
}

func (c *WSConn) ReadMessage() (opcode byte, payload []byte, err error) {
	var (
		fragmenting bool
		fragOpcode  byte
		assembled   []byte
	)
	for {
		var hdr [2]byte
		if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
			return 0, nil, err
		}
		fin := (hdr[0] & 0x80) != 0
		op := hdr[0] & 0x0F
		masked := (hdr[1] & 0x80) != 0
		length := uint64(hdr[1] & 0x7F)
		switch length {
		case 126:
			var ext [2]byte
			if _, err = io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err = io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		if length > maxWSMessageSize || uint64(len(assembled))+length > maxWSMessageSize {
			return 0, nil, errors.New("ws frame too large")
		}
		var mask [4]byte
		if masked {
			if _, err = io.ReadFull(c.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}
		buf := make([]byte, length)
		if _, err = io.ReadFull(c.br, buf); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range buf {
				buf[i] ^= mask[i&3]
			}
		}
		switch op {
		case wsOpPing:
			_ = c.WritePong(buf)
			continue
		case wsOpPong:
			continue
		case wsOpClose:
			return wsOpClose, nil, io.EOF
		case wsOpContinuation:
			if !fragmenting {
				return 0, nil, errors.New("unexpected ws continuation frame")
			}
			assembled = append(assembled, buf...)
			if fin {
				return fragOpcode, assembled, nil
			}
		case wsOpText, wsOpBinary:
			if fragmenting {
				return 0, nil, errors.New("unexpected data frame during fragmentation")
			}
			if fin {
				return op, buf, nil
			}
			fragmenting = true
			fragOpcode = op
			assembled = buf
		default:
			return 0, nil, fmt.Errorf("unsupported ws opcode: 0x%x", op)
		}
	}
}
