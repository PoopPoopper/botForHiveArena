package client

import (
	"bufio"
	"context"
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
	wsGUID            = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxWSMessageBytes = 1 << 20 // 1 MiB safety cap for 256m container limit
)

const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// WSConn is a minimal, zero-dependency RFC 6455 WebSocket client connection.
type WSConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
	closed  bool
}

// DialWS establishes a WebSocket connection to a ws:// or wss:// URL.
func DialWS(ctx context.Context, rawURL string) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse ws url: %w", err)
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return nil, fmt.Errorf("unsupported ws scheme %q", u.Scheme)
	}

	hostPort := u.Host
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		if u.Scheme == "wss" {
			hostPort = net.JoinHostPort(hostPort, "443")
		} else {
			hostPort = net.JoinHostPort(hostPort, "80")
		}
	}

	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return nil, fmt.Errorf("dial ws tcp %s: %w", hostPort, err)
	}

	if u.Scheme == "wss" {
		serverName := u.Hostname()
		tlsConn := tls.Client(conn, &tls.Config{ServerName: serverName})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("ws tls handshake: %w", err)
		}
		conn = tlsConn
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer func() {
		stopCancel()
		_ = conn.SetDeadline(time.Time{})
	}()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	keyBytes := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, keyBytes); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("generate ws key: %w", err)
	}
	secKey := base64.StdEncoding.EncodeToString(keyBytes)

	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	reqText := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		reqURI, u.Host, secKey,
	)
	if _, err := io.WriteString(conn, reqText); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write ws handshake: %w", err)
	}

	br := bufio.NewReader(conn)
	dummyReq, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	resp, err := http.ReadResponse(br, dummyReq)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read ws handshake response: %w", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, fmt.Errorf("ws upgrade failed: HTTP %d", resp.StatusCode)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		_ = conn.Close()
		return nil, fmt.Errorf("ws upgrade missing Upgrade: websocket header")
	}

	expectedAccept := computeAcceptKey(secKey)
	if got := strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")); got != expectedAccept {
		_ = conn.Close()
		return nil, fmt.Errorf("ws invalid Sec-WebSocket-Accept: got %q, want %q", got, expectedAccept)
	}

	return &WSConn{
		conn: conn,
		br:   br,
	}, nil
}

func computeAcceptKey(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// ReadMessage reads the next complete text or binary WebSocket message,
// handling ping/pong and close control frames transparently.
func (w *WSConn) ReadMessage(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = w.conn.SetReadDeadline(time.Now())
	})
	defer func() {
		stopCancel()
		_ = w.conn.SetReadDeadline(time.Time{})
	}()
	if deadline, ok := ctx.Deadline(); ok {
		_ = w.conn.SetReadDeadline(deadline)
	}

	var assembled []byte
	inFragment := false

	for {
		fin, opcode, payload, err := w.readFrame()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}

		switch opcode {
		case opPing:
			_ = w.writeControlFrame(opPong, payload)
		case opPong:
			// Ignore unsolicited pong frames.
		case opClose:
			_ = w.writeControlFrame(opClose, nil)
			return nil, io.EOF
		case opText, opBinary:
			if inFragment {
				return nil, errors.New("ws protocol error: new data frame during fragmented message")
			}
			if fin {
				return payload, nil
			}
			inFragment = true
			assembled = append(assembled[:0], payload...)
		case opContinuation:
			if !inFragment {
				return nil, errors.New("ws protocol error: unexpected continuation frame")
			}
			if len(assembled)+len(payload) > maxWSMessageBytes {
				return nil, fmt.Errorf("ws message exceeds %d bytes", maxWSMessageBytes)
			}
			assembled = append(assembled, payload...)
			if fin {
				return assembled, nil
			}
		default:
			return nil, fmt.Errorf("ws unsupported opcode: 0x%x", opcode)
		}
	}
}

func (w *WSConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err := io.ReadFull(w.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}

	fin = (hdr[0] & 0x80) != 0
	opcode = hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(w.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(w.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > maxWSMessageBytes {
		return false, 0, nil, fmt.Errorf("ws frame payload too large: %d bytes", length)
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(w.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}

	payload = make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(w.br, payload); err != nil {
			return false, 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}
	}

	return fin, opcode, payload, nil
}

func (w *WSConn) writeControlFrame(opcode byte, payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}

	var maskKey [4]byte
	_, _ = io.ReadFull(rand.Reader, maskKey[:])

	frame := make([]byte, 2+4+len(payload))
	frame[0] = 0x80 | (opcode & 0x0F)
	frame[1] = 0x80 | byte(len(payload))
	copy(frame[2:6], maskKey[:])
	for i := range payload {
		frame[6+i] = payload[i] ^ maskKey[i%4]
	}

	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if w.closed {
		return net.ErrClosed
	}
	_ = w.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := w.conn.Write(frame)
	_ = w.conn.SetWriteDeadline(time.Time{})
	return err
}

// Close sends a WebSocket close frame (best effort) and closes the TCP connection.
func (w *WSConn) Close() error {
	_ = w.writeControlFrame(opClose, nil)
	w.writeMu.Lock()
	if w.closed {
		w.writeMu.Unlock()
		return nil
	}
	w.closed = true
	w.writeMu.Unlock()
	return w.conn.Close()
}
