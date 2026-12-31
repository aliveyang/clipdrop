package client

import (
	"bufio"
	"bytes"
	"net"
	"testing"
)

func buildRawServerFrame(fin bool, opcode byte, payload []byte) []byte {
	var b bytes.Buffer
	first := opcode
	if fin {
		first |= 0x80
	}
	b.WriteByte(first)
	n := len(payload)
	switch {
	case n < 126:
		b.WriteByte(byte(n))
	case n <= 0xFFFF:
		b.WriteByte(126)
		b.WriteByte(byte(n >> 8))
		b.WriteByte(byte(n))
	}
	b.Write(payload)
	return b.Bytes()
}

func TestWSConnReadFragmentedMessageWithInterleavedPing(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	ws := &WSConn{conn: c1, br: bufio.NewReader(c1)}

	go func() {
		// Fragment 1 (FIN=0, binary)
		_, _ = c2.Write(buildRawServerFrame(false, wsOpBinary, []byte("hello-")))
		// Interleaved control frame (Ping)
		_, _ = c2.Write(buildRawServerFrame(true, wsOpPing, []byte("p")))
		// Drain pong response from client so Pipe doesn't block
		tmp := make([]byte, 64)
		_, _ = c2.Read(tmp)
		// Fragment 2 (FIN=1, continuation)
		_, _ = c2.Write(buildRawServerFrame(true, wsOpContinuation, []byte("world")))
	}()

	op, payload, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage failed: %v", err)
	}
	if op != wsOpBinary {
		t.Fatalf("expected binary opcode %d, got %d", wsOpBinary, op)
	}
	if string(payload) != "hello-world" {
		t.Fatalf("expected 'hello-world', got %q", string(payload))
	}
}
