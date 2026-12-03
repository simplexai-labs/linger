package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func TestClassifyHostBlocksMetadataAndDisallowedIPs(t *testing.T) {
	for _, tc := range []struct {
		host        string
		wantPrivate bool
		wantErr     error
	}{
		{host: "", wantErr: ErrEmptyHost},
		{host: "metadata.google.internal", wantErr: ErrMetadataHost},
		{host: "metadata.goog.", wantErr: ErrMetadataHost},
		{host: "instance-data.ec2.internal", wantErr: ErrMetadataHost},
		{host: "169.254.169.254", wantErr: ErrDisallowedIP},
		{host: "100.100.100.200", wantErr: ErrDisallowedIP},
		{host: "fd00:ec2::254", wantErr: ErrDisallowedIP},
		{host: "0.0.0.0", wantErr: ErrDisallowedIP},
		{host: "255.255.255.255", wantErr: ErrDisallowedIP},
		{host: "fe80::1", wantErr: ErrDisallowedIP},
		{host: "127.0.0.1", wantPrivate: true},
		{host: "::1", wantPrivate: true},
		{host: "100.88.1.5", wantPrivate: true},
		{host: "fd12:3456:789a::1", wantPrivate: true},
		{host: "mac-studio.local", wantPrivate: true},
		{host: "api.anthropic.com", wantPrivate: false},
		{host: "2001:db8::1", wantPrivate: false},
	} {
		private, err := ClassifyHost(tc.host)
		if !errors.Is(err, tc.wantErr) {
			t.Fatalf("ClassifyHost(%q) err = %v, want %v", tc.host, err, tc.wantErr)
		}
		if err == nil && private != tc.wantPrivate {
			t.Fatalf("ClassifyHost(%q) private = %v, want %v", tc.host, private, tc.wantPrivate)
		}
	}
}

func TestFilterDialAddrsHandlesDualStackAndPlainHTTP(t *testing.T) {
	allowed, err := FilterDialAddrs([]netip.Addr{
		netip.MustParseAddr("fe80::1"),
		netip.MustParseAddr("192.168.1.42"),
	}, true)
	if err != nil || len(allowed) != 1 || allowed[0] != netip.MustParseAddr("192.168.1.42") {
		t.Fatalf("dual-stack .local = (%v, %v), want [192.168.1.42]", allowed, err)
	}
	if _, err := FilterDialAddrs([]netip.Addr{netip.MustParseAddr("93.184.216.34")}, true); !errors.Is(err, ErrPlainHTTPPublic) {
		t.Fatalf("public IP with requirePrivate = %v, want ErrPlainHTTPPublic", err)
	}
	if _, err := FilterDialAddrs([]netip.Addr{netip.MustParseAddr("100.100.100.200")}, false); !errors.Is(err, ErrDisallowedIP) {
		t.Fatalf("Alibaba IMDS = %v, want ErrDisallowedIP", err)
	}
}

func TestOrderIPv4FirstPreservesRelativeOrder(t *testing.T) {
	got := orderIPv4First([]netip.Addr{
		netip.MustParseAddr("::1"),
		netip.MustParseAddr("2001:db8::1"),
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("::ffff:192.168.1.2"),
		netip.MustParseAddr("2001:db8::2"),
	})
	want := []netip.Addr{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("192.168.1.2"),
		netip.MustParseAddr("::1"),
		netip.MustParseAddr("2001:db8::1"),
		netip.MustParseAddr("2001:db8::2"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("orderIPv4First = %v, want %v", got, want)
	}
}

func TestDialContextOrdersIPv4FirstAndPreservesGuards(t *testing.T) {
	lookup := func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("169.254.169.254"),
			netip.MustParseAddr("fe80::1"),
			netip.MustParseAddr("::1"),
			netip.MustParseAddr("127.0.0.1"),
		}, nil
	}

	var dialed []string
	dial := dialContextWith(true, lookup, func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		if address == "127.0.0.1:8080" {
			return nil, errors.New("v4 refused")
		}
		client, server := net.Pipe()
		_ = server.Close()
		return client, nil
	})
	conn, err := dial(t.Context(), "tcp", "localhost:8080")
	if err != nil {
		t.Fatalf("dial(localhost) error = %v", err)
	}
	_ = conn.Close()
	if want := []string{"127.0.0.1:8080", "[::1]:8080"}; !slices.Equal(dialed, want) {
		t.Fatalf("dial order = %v, want %v (disallowed IPs must be filtered and IPv4 tried first)", dialed, want)
	}

	publicDialed := false
	blocked := dialContextWith(
		true,
		func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		func(_ context.Context, _, _ string) (net.Conn, error) {
			publicDialed = true
			return nil, errors.New("should not dial")
		},
	)
	if _, err := blocked(t.Context(), "tcp", "example.com:80"); !errors.Is(err, ErrPlainHTTPPublic) || publicDialed {
		t.Fatalf("blocked public dial = (err=%v, dialed=%v), want (ErrPlainHTTPPublic, false)", err, publicDialed)
	}

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	realConn, err := DialContext(true, 5*time.Second)(t.Context(), "tcp", net.JoinHostPort("localhost", port))
	if err != nil {
		t.Fatalf("DialContext(localhost:%s) failed: %v", port, err)
	}
	_ = realConn.Close()
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("DialContext(localhost:%s) took %v, expected immediate IPv4 loopback connect", port, elapsed)
	}
}
