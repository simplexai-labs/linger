package mobilegateway

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDirectURLsFromAddrs(t *testing.T) {
	t.Parallel()

	toIPNet := func(cidr string) net.Addr {
		t.Helper()
		ip, network, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatalf("parse cidr %q: %v", cidr, err)
		}
		return &net.IPNet{IP: ip, Mask: network.Mask}
	}

	addrs := []net.Addr{
		toIPNet("127.0.0.1/8"),
		toIPNet("169.254.10.2/16"),
		toIPNet("100.63.255.255/32"),
		toIPNet("100.128.0.0/32"),
		toIPNet("100.88.12.34/32"),
		toIPNet("100.64.0.1/10"),
		toIPNet("100.127.255.254/10"),
		toIPNet("192.168.1.20/24"),
		toIPNet("10.0.0.5/8"),
		toIPNet("192.168.1.20/24"),
		toIPNet("8.8.8.8/32"),
		toIPNet("fd7a:115c:a1e0::1/128"),
		&net.TCPAddr{IP: net.ParseIP("192.168.1.99"), Port: 80},
	}

	got := directURLsFromAddrs(addrs, 39081)
	want := []string{
		"ws://192.168.1.20:39081",
		"ws://10.0.0.5:39081",
		"ws://100.88.12.34:39081",
		"ws://100.64.0.1:39081",
		"ws://100.127.255.254:39081",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("directURLsFromAddrs() = %v, want %v", got, want)
	}

	if empty := directURLsFromAddrs(nil, 39081); empty == nil || len(empty) != 0 {
		t.Fatalf("directURLsFromAddrs(nil) = %#v, want non-nil empty slice", empty)
	}
}

func TestClassifyDirectAddresses(t *testing.T) {
	t.Parallel()

	lan, tailscale := classifyDirectAddresses([]string{
		"ws://192.168.1.20:39081",
		"ws://10.0.0.5:39081",
		"ws://192.168.1.20:39082",
		"ws://100.88.12.34:39081",
		"ws://100.64.0.1:39081",
		"ws://100.127.255.254:39081",
		"ws://100.63.255.255:39081",
		"ws://100.128.0.0:39081",
		"ws://8.8.8.8:39081",
		"ws://[fd7a:115c:a1e0::1]:39081",
		"not a url",
	})

	wantLAN := []string{"192.168.1.20", "10.0.0.5"}
	wantTailscale := []string{"100.88.12.34", "100.64.0.1", "100.127.255.254"}
	if !slices.Equal(lan, wantLAN) {
		t.Fatalf("lan = %v, want %v", lan, wantLAN)
	}
	if !slices.Equal(tailscale, wantTailscale) {
		t.Fatalf("tailscale = %v, want %v", tailscale, wantTailscale)
	}

	emptyLAN, emptyTailscale := classifyDirectAddresses(nil)
	if emptyLAN == nil || len(emptyLAN) != 0 || emptyTailscale == nil || len(emptyTailscale) != 0 {
		t.Fatalf("classifyDirectAddresses(nil) = (%#v, %#v), want non-nil empty slices", emptyLAN, emptyTailscale)
	}
}

func TestRelaySpareReadIdleTimeoutAndPingRefresh(t *testing.T) {
	t.Parallel()

	t.Run("pings refresh idle deadline until server stops pinging", func(t *testing.T) {
		serverReady := make(chan *websocket.Conn, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			serverReady <- conn
		}))
		defer srv.Close()

		clientConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		wire := newWSWire(clientConn)
		defer wire.Close(closeNormal, "")

		serverConn := <-serverReady
		defer serverConn.Close()

		pongs := make(chan string, 8)
		serverConn.SetPongHandler(func(data string) error {
			pongs <- data
			return nil
		})
		serverReadDone := make(chan struct{})
		go func() {
			defer close(serverReadDone)
			for {
				if _, _, err := serverConn.ReadMessage(); err != nil {
					return
				}
			}
		}()
		defer func() {
			_ = serverConn.Close()
			<-serverReadDone
		}()

		const idleTimeout = 350 * time.Millisecond
		readErr := make(chan error, 1)
		go func() {
			_, err := wire.ReadIdle(context.Background(), idleTimeout)
			readErr <- err
		}()

		// Send 3 pings spaced 150ms apart (total >= 450ms > 350ms idle timeout),
		// confirming each echoed Pong before advancing so deadline refreshes are
		// verified directly rather than assumed.
		for _, payload := range []string{"keep-1", "keep-2", "keep-3"} {
			time.Sleep(150 * time.Millisecond)
			if err := serverConn.WriteControl(websocket.PingMessage, []byte(payload), time.Now().Add(time.Second)); err != nil {
				t.Fatalf("write ping %q: %v", payload, err)
			}
			select {
			case got := <-pongs:
				if got != payload {
					t.Fatalf("pong payload = %q, want %q", got, payload)
				}
			case err := <-readErr:
				t.Fatalf("ReadIdle returned early despite ping %q: %v", payload, err)
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for pong %q", payload)
			}
		}
		select {
		case err := <-readErr:
			t.Fatalf("ReadIdle returned early despite pings: %v", err)
		default:
		}

		// Stop pinging: ReadIdle must time out instead of hanging forever.
		select {
		case err := <-readErr:
			if err == nil {
				t.Fatal("expected idle timeout error, got nil")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("ReadIdle hung after pings stopped")
		}
	})

	t.Run("returns first binary message cleanly", func(t *testing.T) {
		serverReady := make(chan *websocket.Conn, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			serverReady <- conn
		}))
		defer srv.Close()

		clientConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		wire := newWSWire(clientConn)
		defer wire.Close(closeNormal, "")

		serverConn := <-serverReady
		defer serverConn.Close()

		pongs := make(chan string, 2)
		serverConn.SetPongHandler(func(data string) error {
			pongs <- data
			return nil
		})
		serverReadDone := make(chan struct{})
		go func() {
			defer close(serverReadDone)
			for {
				if _, _, err := serverConn.ReadMessage(); err != nil {
					return
				}
			}
		}()
		defer func() {
			_ = serverConn.Close()
			<-serverReadDone
		}()

		readResult := make(chan struct {
			msg []byte
			err error
		}, 1)
		go func() {
			got, err := wire.ReadIdle(context.Background(), 2*time.Second)
			readResult <- struct {
				msg []byte
				err error
			}{msg: got, err: err}
		}()

		if err := serverConn.WriteControl(websocket.PingMessage, []byte("p"), time.Now().Add(time.Second)); err != nil {
			t.Fatalf("write ping: %v", err)
		}
		select {
		case got := <-pongs:
			if got != "p" {
				t.Fatalf("pong payload = %q, want %q", got, "p")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for pong before binary message")
		}
		if err := serverConn.WriteMessage(websocket.BinaryMessage, []byte("noise-msg-1")); err != nil {
			t.Fatalf("write binary message: %v", err)
		}

		res := <-readResult
		if res.err != nil {
			t.Fatalf("ReadIdle: %v", res.err)
		}
		if string(res.msg) != "noise-msg-1" {
			t.Fatalf("got %q, want %q", string(res.msg), "noise-msg-1")
		}
	})
}

func TestConfigureTCPSendBuffer(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer := <-accepted
	defer peer.Close()

	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("expected *net.TCPConn, got %T", conn)
	}
	if err := configureTCPSendBuffer(tcp); err != nil {
		t.Fatalf("configureTCPSendBuffer: %v", err)
	}
}
