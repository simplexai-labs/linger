// Package webaccess implements local-first anonymous web search and page
// reading for the Local Computer Daemon: an isolated headless Chromium pool
// (CH2), an anonymous zero-CDP real browser window fallback (CH3), and an
// authenticated loopback HTTP bridge for the TeamHub CLI.
package webaccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/netguard"
)

var (
	// ErrInvalidURL indicates a malformed or non-HTTP(S) URL.
	ErrInvalidURL = errors.New("invalid public http/https URL")
	// ErrIntranetAddress indicates the URL targets loopback, private, CGNAT,
	// link-local, ULA, multicast, cloud metadata, or single-label/local hosts
	// that must never enter any browser channel.
	ErrIntranetAddress = errors.New("intranet, loopback, link-local, and metadata addresses are not allowed in browser channels")
	// ErrTooManyRedirects indicates a redirect chain exceeded the hop budget.
	ErrTooManyRedirects = errors.New("too many redirects")
)

const (
	defaultMaxRedirects       = 5
	defaultPreflightTimeout   = 4 * time.Second
	defaultPreflightUserAgent = "Mozilla/5.0 (compatible; LingerWebAccess/1.0)"
)

// lookupNetIP resolves host to IP addresses; overridden in unit tests.
var lookupNetIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// isPublicIP reports whether addr is a globally routable unicast address
// (not disallowed, not private/loopback/CGNAT/ULA).
func isPublicIP(addr netip.Addr) bool {
	ip := addr.Unmap()
	if !ip.IsValid() {
		return false
	}
	if netguard.IsDisallowedIP(ip) || netguard.IsPrivateIP(ip) {
		return false
	}
	return ip.IsGlobalUnicast()
}

// ValidatePublicURL parses rawURL, verifies it is http(s) without embedded
// credentials, and confirms that its host and every resolved IP address are
// globally routable public addresses.
func ValidatePublicURL(ctx context.Context, rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: URL is empty", ErrInvalidURL)
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrInvalidURL, parsed.Scheme)
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("%w: URL credentials are not allowed", ErrInvalidURL)
	}
	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: missing host", ErrInvalidURL)
	}
	if err := validatePublicHost(ctx, host); err != nil {
		return nil, err
	}
	return parsed, nil
}

// validatePublicHost verifies that host is not a local/metadata/private name
// or IP, and that every DNS record returned for host is a public IP.
func validatePublicHost(ctx context.Context, host string) error {
	private, err := netguard.ClassifyHost(host)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrIntranetAddress, err)
	}
	if private {
		return fmt.Errorf("%w: host %q is local or private", ErrIntranetAddress, host)
	}
	normalized := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
	if addr, parseErr := netip.ParseAddr(normalized); parseErr == nil {
		if !isPublicIP(addr) {
			return fmt.Errorf("%w: address %s is not globally routable", ErrIntranetAddress, addr)
		}
		return nil
	}
	ips, err := lookupNetIP(ctx, normalized)
	if err != nil {
		return fmt.Errorf("resolve host %q: %w", normalized, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("resolve host %q: no IP addresses returned", normalized)
	}
	// Fail closed if any record resolves to a non-public IP so dual-record
	// DNS responses cannot slip a private address past browser checks.
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return fmt.Errorf("%w: host %q resolved to non-public IP %s", ErrIntranetAddress, normalized, ip.Unmap())
		}
	}
	return nil
}

// publicOnlyDialContext dials only verified public IP addresses to prevent
// DNS rebinding during preflight redirect inspection.
func publicOnlyDialContext(timeout time.Duration) func(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 15 * time.Second}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if err := validatePublicHost(ctx, host); err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(strings.TrimRight(strings.ToLower(host), ".")); parseErr == nil {
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		ips, err := lookupNetIP(ctx, strings.TrimRight(strings.ToLower(host), "."))
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, ip := range ips {
			if !isPublicIP(ip) {
				return nil, fmt.Errorf("%w: non-public IP %s", ErrIntranetAddress, ip.Unmap())
			}
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		if lastErr == nil {
			return nil, fmt.Errorf("no public IP addresses for %s", host)
		}
		return nil, lastErr
	}
}

// PreflightPublicRedirects validates rawURL and follows up to maxRedirects
// HTTP 3xx hops without cookies to confirm no redirect lands on an intranet,
// loopback, link-local, or cloud metadata target before launching a zero-CDP
// browser window. Non-intranet network/TLS failures on the preflight probe are
// non-fatal once rawURL itself has passed ValidatePublicURL.
func PreflightPublicRedirects(ctx context.Context, rawURL string, maxRedirects int) (*url.URL, error) {
	current, err := ValidatePublicURL(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	if maxRedirects <= 0 {
		maxRedirects = defaultMaxRedirects
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultPreflightTimeout)
	defer cancel()

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = publicOnlyDialContext(defaultPreflightTimeout)
	client := &http.Client{
		Transport: transport,
		Timeout:   defaultPreflightTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	for hop := 0; hop <= maxRedirects; hop++ {
		req, reqErr := http.NewRequestWithContext(probeCtx, http.MethodHead, current.String(), nil)
		if reqErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidURL, reqErr)
		}
		req.Header.Set("User-Agent", defaultPreflightUserAgent)
		resp, doErr := client.Do(req)
		if doErr != nil {
			if errors.Is(doErr, ErrIntranetAddress) {
				return nil, doErr
			}
			// Public site rejected HEAD or timed out quickly; initial URL and
			// all preceding hops were verified public.
			return current, nil
		}
		_ = resp.Body.Close()
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return current, nil
		}
		location := strings.TrimSpace(resp.Header.Get("Location"))
		if location == "" {
			return current, nil
		}
		if hop == maxRedirects {
			return nil, ErrTooManyRedirects
		}
		nextRef, parseErr := url.Parse(location)
		if parseErr != nil {
			return nil, fmt.Errorf("%w: invalid redirect target: %w", ErrInvalidURL, parseErr)
		}
		nextURL := current.ResolveReference(nextRef)
		validated, valErr := ValidatePublicURL(probeCtx, nextURL.String())
		if valErr != nil {
			return nil, valErr
		}
		current = validated
	}
	return current, nil
}
