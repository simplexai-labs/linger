package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/simplexai-labs/linger/apps/relay/internal/relay"
	"golang.org/x/crypto/curve25519"
)

func TestNewHTTPServerTimeouts(t *testing.T) {
	srv := newHTTPServer("127.0.0.1:0", http.NewServeMux())
	if srv.ReadHeaderTimeout != readHeaderTimeout {
		t.Fatalf("ReadHeaderTimeout = %v, want %v", srv.ReadHeaderTimeout, readHeaderTimeout)
	}
	if srv.ReadTimeout != readTimeout {
		t.Fatalf("ReadTimeout = %v, want %v", srv.ReadTimeout, readTimeout)
	}
	if srv.WriteTimeout != writeTimeout {
		t.Fatalf("WriteTimeout = %v, want %v", srv.WriteTimeout, writeTimeout)
	}
	if srv.IdleTimeout != idleTimeout {
		t.Fatalf("IdleTimeout = %v, want %v", srv.IdleTimeout, idleTimeout)
	}
}

func TestHTTPServerTimeoutsProtectHTTPWithoutBreakingWebSockets(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	relayServer := relay.New(relay.Options{Logger: logger})

	slowWriteErr := make(chan error, 1)
	slowReadErr := make(chan error, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow-write", func(w http.ResponseWriter, _ *http.Request) {
		chunk := bytes.Repeat([]byte("x"), 64*1024)
		var writeErr error
		for range 256 {
			if _, err := w.Write(chunk); err != nil {
				writeErr = err
				break
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
		slowWriteErr <- writeErr
	})
	mux.HandleFunc("POST /slow-post", func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		slowReadErr <- err
		if err != nil {
			http.Error(w, "read failed", http.StatusRequestTimeout)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/", relayServer.Handler())

	httpServer := newHTTPServer("127.0.0.1:0", mux)
	// Shorten all HTTP server timeouts to prove WebSockets outlive them while
	// idle/slow HTTP clients are disconnected promptly.
	const testTimeout = 150 * time.Millisecond
	httpServer.ReadHeaderTimeout = testTimeout
	httpServer.ReadTimeout = testTimeout
	httpServer.WriteTimeout = testTimeout
	httpServer.IdleTimeout = testTimeout

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
		_ = relayServer.Shutdown(ctx)
	})

	addr := listener.Addr().String()
	wsBase := "ws://" + addr

	t.Run("long-lived WebSocket splice survives past WriteTimeout ReadTimeout and IdleTimeout", func(t *testing.T) {
		private := make([]byte, 32)
		if _, err := rand.Read(private); err != nil {
			t.Fatal(err)
		}
		public, err := curve25519.X25519(private, curve25519.Basepoint)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(public)
		hostID := hex.EncodeToString(sum[:16])

		control, resp, err := websocket.DefaultDialer.Dial(wsBase+"/v1/host", nil)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			t.Fatalf("dial host: %v", err)
		}
		t.Cleanup(func() { _ = control.Close() })

		var challenge struct {
			Type     string `json:"type"`
			RelayKey string `json:"relay_key"`
			Nonce    string `json:"nonce"`
		}
		if err := control.ReadJSON(&challenge); err != nil {
			t.Fatalf("read challenge: %v", err)
		}
		relayKey, _ := base64.RawURLEncoding.DecodeString(challenge.RelayKey)
		nonce, _ := base64.RawURLEncoding.DecodeString(challenge.Nonce)
		shared, err := curve25519.X25519(private, relayKey)
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, shared)
		mac.Write([]byte("linger-relay-host/1"))
		mac.Write(nonce)
		mac.Write(public)
		proof := mac.Sum(nil)

		if err := control.WriteJSON(map[string]any{
			"type":     "hello",
			"host_key": base64.RawURLEncoding.EncodeToString(public),
			"proof":    base64.RawURLEncoding.EncodeToString(proof),
		}); err != nil {
			t.Fatal(err)
		}
		var ready struct {
			Type string `json:"type"`
		}
		if err := control.ReadJSON(&ready); err != nil || ready.Type != "ready" {
			t.Fatalf("expected ready, got %+v err=%v", ready, err)
		}

		// Wait 3x http.Server timeouts before even opening a phone splice.
		time.Sleep(3 * testTimeout)

		phone, phoneResp, err := websocket.DefaultDialer.Dial(wsBase+"/v1/connect/"+hostID, nil)
		if phoneResp != nil && phoneResp.Body != nil {
			_ = phoneResp.Body.Close()
		}
		if err != nil {
			t.Fatalf("dial phone: %v", err)
		}
		t.Cleanup(func() { _ = phone.Close() })

		var openMsg struct {
			Type   string `json:"type"`
			Conn   string `json:"conn"`
			Ticket string `json:"ticket"`
		}
		_ = control.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := control.ReadJSON(&openMsg); err != nil || openMsg.Type != "open" {
			t.Fatalf("expected open, got %+v err=%v", openMsg, err)
		}

		data, dataResp, err := websocket.DefaultDialer.Dial(wsBase+"/v1/host/data/"+openMsg.Conn+"?ticket="+openMsg.Ticket, nil)
		if dataResp != nil && dataResp.Body != nil {
			_ = dataResp.Body.Close()
		}
		if err != nil {
			t.Fatalf("dial data: %v", err)
		}
		t.Cleanup(func() { _ = data.Close() })

		// Sleep another 3x WriteTimeout on the active splice, then exchange frames both ways.
		time.Sleep(3 * testTimeout)

		wantToHost := []byte("phone-after-write-timeout")
		if err := phone.WriteMessage(websocket.BinaryMessage, wantToHost); err != nil {
			t.Fatalf("phone write failed after WriteTimeout: %v", err)
		}
		_ = data.SetReadDeadline(time.Now().Add(2 * time.Second))
		kind, gotToHost, err := data.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(gotToHost, wantToHost) {
			t.Fatalf("host data read failed: kind=%d got=%q err=%v", kind, gotToHost, err)
		}

		wantToPhone := []byte("host-after-write-timeout")
		if err := data.WriteMessage(websocket.BinaryMessage, wantToPhone); err != nil {
			t.Fatalf("data write failed after WriteTimeout: %v", err)
		}
		_ = phone.SetReadDeadline(time.Now().Add(2 * time.Second))
		kind, gotToPhone, err := phone.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(gotToPhone, wantToPhone) {
			t.Fatalf("phone read failed: kind=%d got=%q err=%v", kind, gotToPhone, err)
		}
	})

	t.Run("IdleTimeout closes idle HTTP keep-alive connection", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read healthz response: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "ok" {
			t.Fatalf("unexpected healthz response: %d %q", resp.StatusCode, body)
		}

		// Keep-alive socket sits idle; server must close it after IdleTimeout.
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 1)
		n, err := reader.Read(buf)
		if err == nil || n != 0 {
			t.Fatalf("expected idle keep-alive connection to be closed, got n=%d err=%v", n, err)
		}
	})

	t.Run("ReadTimeout aborts slow POST body", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		// Advertise 100 bytes but send only 5 and stall.
		if _, err := io.WriteString(conn, "POST /slow-post HTTP/1.1\r\nHost: localhost\r\nContent-Length: 100\r\n\r\nhello"); err != nil {
			t.Fatal(err)
		}

		select {
		case err := <-slowReadErr:
			if err == nil {
				t.Fatal("expected ReadTimeout error for stalled POST body")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("server did not abort stalled POST body within timeout")
		}
	})

	t.Run("WriteTimeout aborts slow-reading HTTP client", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if tcpConn, ok := conn.(*net.TCPConn); ok {
			_ = tcpConn.SetReadBuffer(4096)
		}

		if _, err := io.WriteString(conn, "GET /slow-write HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatal(err)
		}

		select {
		case err := <-slowWriteErr:
			if err == nil {
				t.Fatal("expected WriteTimeout error when client stops reading")
			}
			var netErr net.Error
			if !errors.As(err, &netErr) || !netErr.Timeout() {
				t.Fatalf("expected timeout error from slow write, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("server did not abort slow-reading HTTP client within WriteTimeout")
		}
	})
}
