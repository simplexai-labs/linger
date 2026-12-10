package webaccess

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func withMockLookup(t *testing.T, fn func(context.Context, string) ([]netip.Addr, error)) {
	t.Helper()
	prev := lookupNetIP
	lookupNetIP = fn
	t.Cleanup(func() { lookupNetIP = prev })
}

func withMockBrowserExec(t *testing.T, path string) {
	t.Helper()
	prev := discoverBrowserExecutable
	discoverBrowserExecutable = func([]string) string { return path }
	t.Cleanup(func() { discoverBrowserExecutable = prev })
}

func TestValidatePublicURL(t *testing.T) {
	withMockLookup(t, func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "public.example":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "public-v6.example":
			return []netip.Addr{netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946")}, nil
		case "rebind.example":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("127.0.0.1")}, nil
		case "private-dns.example":
			return []netip.Addr{netip.MustParseAddr("10.0.0.42")}, nil
		case "cgnat.example":
			return []netip.Addr{netip.MustParseAddr("100.64.0.12")}, nil
		case "imds-v6.example":
			return []netip.Addr{netip.MustParseAddr("fd00:ec2::254")}, nil
		default:
			return nil, errors.New("nxdomain")
		}
	})

	allowed := []string{
		"https://public.example/docs",
		"http://public-v6.example/",
		"https://93.184.216.34/page",
		"https://[2606:2800:220:1:248:1893:25c8:1946]/",
	}
	for _, raw := range allowed {
		if _, err := ValidatePublicURL(context.Background(), raw); err != nil {
			t.Fatalf("ValidatePublicURL(%q) unexpectedly failed: %v", raw, err)
		}
	}

	intranet := []string{
		"http://127.0.0.1:8080/admin",
		"http://[::1]/secret",
		"http://localhost:3000",
		"http://10.0.0.1/",
		"http://172.16.5.4/",
		"http://192.168.1.10/",
		"http://100.64.0.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/",
		"http://[fe80::1]/",
		"http://[fd12:3456::1]/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://nas.local/",
		"http://intranet/",
		"https://rebind.example/",
		"https://private-dns.example/",
		"https://cgnat.example/",
		"https://imds-v6.example/",
	}
	for _, raw := range intranet {
		_, err := ValidatePublicURL(context.Background(), raw)
		if !errors.Is(err, ErrIntranetAddress) {
			t.Fatalf("ValidatePublicURL(%q) err = %v, want ErrIntranetAddress", raw, err)
		}
	}

	invalid := []string{
		"",
		"file:///etc/passwd",
		"ftp://public.example/file",
		"https://user:pass@public.example/",
		"javascript:alert(1)",
	}
	for _, raw := range invalid {
		_, err := ValidatePublicURL(context.Background(), raw)
		if !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("ValidatePublicURL(%q) err = %v, want ErrInvalidURL", raw, err)
		}
	}
}

func TestClassifyPageAndSERPSignals(t *testing.T) {
	longBody := strings.Repeat("a", MinBodyLength+10)
	shortBody := "short content"

	cases := []struct {
		name string
		obs  PageObservation
		want string
	}{
		{name: "ok_long_body", obs: PageObservation{URL: "https://example.com", Text: longBody, HTTPStatus: 200}, want: SignalOK},
		{name: "short_body", obs: PageObservation{URL: "https://example.com", Text: shortBody, HTTPStatus: 200}, want: SignalShortBody},
		{name: "login_401", obs: PageObservation{URL: "https://example.com", Text: longBody, HTTPStatus: 401}, want: SignalLogin},
		{name: "login_www_authenticate", obs: PageObservation{URL: "https://example.com", Text: longBody, WWWAuthenticate: true}, want: SignalLogin},
		{name: "login_sso_google", obs: PageObservation{URL: "https://accounts.google.com/v3/signin", Text: longBody}, want: SignalLogin},
		{name: "login_sso_okta", obs: PageObservation{URL: "https://acme.okta.com/login/default", Text: longBody}, want: SignalLogin},
		{name: "login_sso_feishu", obs: PageObservation{URL: "https://accounts.feishu.cn/accounts/page/login", Text: longBody}, want: SignalLogin},
		{name: "login_password_short", obs: PageObservation{URL: "https://example.com/signin", Text: shortBody, HasPasswordInput: true}, want: SignalLogin},
		{name: "password_input_with_long_article_is_ok", obs: PageObservation{URL: "https://example.com/article", Text: longBody, HasPasswordInput: true}, want: SignalOK},
		{name: "captcha_429", obs: PageObservation{URL: "https://example.com", Text: longBody, HTTPStatus: 429}, want: SignalCaptcha},
		{name: "captcha_cf_mitigated", obs: PageObservation{URL: "https://example.com", Text: longBody, CFMitigatedChallenge: true}, want: SignalCaptcha},
		{name: "captcha_google_sorry", obs: PageObservation{URL: "https://www.google.com/sorry/index?continue=...", Text: longBody}, want: SignalCaptcha},
		{name: "captcha_recaptcha_iframe", obs: PageObservation{URL: "https://example.com", Text: longBody, IframeURLs: []string{"https://www.google.com/recaptcha/api2/anchor"}}, want: SignalCaptcha},
		{name: "captcha_hcaptcha_iframe", obs: PageObservation{URL: "https://example.com", Text: longBody, IframeURLs: []string{"https://newassets.hcaptcha.com/captcha/v1/frame"}}, want: SignalCaptcha},
		{name: "captcha_cloudflare_iframe", obs: PageObservation{URL: "https://example.com", Text: longBody, IframeURLs: []string{"https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/g"}}, want: SignalCaptcha},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyPage(tc.obs); got != tc.want {
				t.Fatalf("ClassifyPage() = %q, want %q", got, tc.want)
			}
		})
	}

	if got := ClassifySERP(PageObservation{URL: "https://www.google.com/search?q=empty", Text: ""}); got != SignalOK {
		t.Fatalf("ClassifySERP(clean zero results) = %q, want %q", got, SignalOK)
	}
	if got := ClassifySERP(PageObservation{URL: "https://www.google.com/sorry/index"}); got != SignalCaptcha {
		t.Fatalf("ClassifySERP(google sorry) = %q, want %q", got, SignalCaptcha)
	}

	body, truncated := truncateBody(strings.Repeat("x", MaxBodyLength+50))
	if !truncated || len(body) != MaxBodyLength {
		t.Fatalf("truncateBody() len=%d truncated=%v, want %d true", len(body), truncated, MaxBodyLength)
	}
}

func TestBrowserArgsInvariants(t *testing.T) {
	headlessArgs := headlessBrowserArgs("/tmp/anon-headless")
	joinedHeadless := strings.Join(headlessArgs, " ")
	for _, want := range []string{"--headless=new", "--incognito", "--user-data-dir=/tmp/anon-headless", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0"} {
		if !strings.Contains(joinedHeadless, want) {
			t.Fatalf("headlessBrowserArgs missing %q: %v", want, headlessArgs)
		}
	}

	winArgs := anonymousWindowBrowserArgs("/tmp/anon-win", "https://example.com")
	joinedWin := strings.Join(winArgs, " ")
	for _, forbidden := range []string{"--remote-debugging-port", "--remote-debugging-pipe"} {
		if strings.Contains(joinedWin, forbidden) {
			t.Fatalf("anonymousWindowBrowserArgs must never contain %q: %v", forbidden, winArgs)
		}
	}
	for _, want := range []string{"--user-data-dir=/tmp/anon-win", "--force-renderer-accessibility", "--incognito", "--new-window"} {
		if !strings.Contains(joinedWin, want) {
			t.Fatalf("anonymousWindowBrowserArgs missing %q: %v", want, winArgs)
		}
	}
}

func TestSearchURLBuildersAndUnwrap(t *testing.T) {
	req := normalizeSearchRequest(SearchRequest{
		Query:   "golang 1.24",
		Limit:   5,
		Recency: "month",
		Sites:   []string{"https://go.dev/", "pkg.go.dev"},
	})
	gURL := buildGoogleSearchURL(req)
	if !strings.Contains(gURL, "tbs=qdr%3Am") || !strings.Contains(gURL, "site%3Ago.dev") || !strings.Contains(gURL, "site%3Apkg.go.dev") {
		t.Fatalf("unexpected google URL: %s", gURL)
	}
	bURL := buildBingSearchURL(req)
	if !strings.Contains(bURL, "count=5") || !strings.Contains(bURL, "ez3") {
		t.Fatalf("unexpected bing URL: %s", bURL)
	}

	bingEncoded := "a1" + base64.RawURLEncoding.EncodeToString([]byte("https://go.dev/doc/go1.24"))
	results := extractSERPResults("bing", []serpLink{
		{Title: "Bing Home", URL: "https://www.bing.com/news"},
		{Title: "Go 1.24", URL: "https://www.bing.com/ck/a?u=" + bingEncoded, Snippet: "Release notes"},
		{Title: "Go 1.24 Dup", URL: "https://go.dev/doc/go1.24"},
	}, 10)
	if len(results) != 1 || results[0].URL != "https://go.dev/doc/go1.24" || results[0].Snippet != "Release notes" {
		t.Fatalf("unexpected bing results: %+v", results)
	}

	gResults := extractSERPResults("google", []serpLink{
		{Title: "Google Help", URL: "https://support.google.com/websearch"},
		{Title: "Go Release", URL: "https://www.google.com/url?q=https%3A%2F%2Fgo.dev%2Fdl%2F&sa=U", Snippet: "Downloads"},
	}, 10)
	if len(gResults) != 1 || gResults[0].URL != "https://go.dev/dl/" {
		t.Fatalf("unexpected google results: %+v", gResults)
	}
}

func TestHeadlessPoolWithMockCDP(t *testing.T) {
	withMockLookup(t, func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "example.com", "redirect.example", "www.google.com", "www.bing.com":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		default:
			return nil, errors.New("nxdomain")
		}
	})

	var (
		activePages     atomic.Int32
		maxSeenPages    atomic.Int32
		disposedCount   atomic.Int32
		failedRequests  atomic.Int32
		browserClosed   atomic.Bool
		slowOpenEnabled atomic.Bool
	)
	profileDir := t.TempDir()
	doneCh := make(chan struct{})
	var closeOnce sync.Once
	stopInst := func() {
		closeOnce.Do(func() {
			browserClosed.Store(true)
			close(doneCh)
		})
	}

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		var (
			writeMu    sync.Mutex
			sessionID  = "sess-1"
			targetID   = "target-1"
			navURL     string
			fetchReply = make(chan string, 4)
		)
		sendJSON := func(v any) {
			writeMu.Lock()
			defer writeMu.Unlock()
			_ = conn.WriteJSON(v)
		}

		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg struct {
				ID     uint64          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			switch msg.Method {
			case "Browser.close":
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
				stopInst()
				return
			case "Target.createBrowserContext":
				cur := activePages.Add(1)
				for {
					prev := maxSeenPages.Load()
					if cur <= prev || maxSeenPages.CompareAndSwap(prev, cur) {
						break
					}
				}
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{"browserContextId": "ctx-1"}})
			case "Target.disposeBrowserContext":
				activePages.Add(-1)
				disposedCount.Add(1)
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
			case "Target.createTarget":
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{"targetId": targetID}})
			case "Target.attachToTarget":
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{"sessionId": sessionID}})
			case "Page.enable", "Network.enable", "Fetch.enable":
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
			case "Fetch.failRequest":
				failedRequests.Add(1)
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
				select {
				case fetchReply <- "fail":
				default:
				}
			case "Fetch.continueRequest":
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
				select {
				case fetchReply <- "continue":
				default:
				}
			case "Page.navigate":
				var p struct {
					URL string `json:"url"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				navURL = p.URL
				if strings.Contains(navURL, "google.com") {
					// Simulate unreachable Google timing out without blocking the reader loop.
					reqID := msg.ID
					go func() {
						time.Sleep(400 * time.Millisecond)
						sendJSON(map[string]any{"id": reqID, "result": map[string]any{"frameId": targetID, "errorText": "net::ERR_CONNECTION_TIMED_OUT"}})
					}()
					continue
				}
				if strings.Contains(navURL, "redirect.example") {
					// Simulate a 302 redirect to loopback in a goroutine so the
					// mock server keeps reading Fetch.failRequest from the client.
					reqID := msg.ID
					go func() {
						sendJSON(map[string]any{
							"sessionId": sessionID,
							"method":    "Fetch.requestPaused",
							"params": map[string]any{
								"requestId":    "req-ssrf",
								"resourceType": "Document",
								"request":      map[string]any{"url": "http://127.0.0.1:9999/secret"},
							},
						})
						action := <-fetchReply
						if action == "fail" {
							sendJSON(map[string]any{"id": reqID, "result": map[string]any{"frameId": targetID, "errorText": "net::ERR_BLOCKED_BY_CLIENT"}})
						} else {
							sendJSON(map[string]any{"id": reqID, "result": map[string]any{"frameId": targetID}})
						}
					}()
					continue
				}
				if slowOpenEnabled.Load() {
					time.Sleep(120 * time.Millisecond)
				}
				sendJSON(map[string]any{"id": msg.ID, "result": map[string]any{"frameId": targetID}})
				sendJSON(map[string]any{
					"sessionId": sessionID,
					"method":    "Network.responseReceived",
					"params": map[string]any{
						"frameId": targetID,
						"type":    "Document",
						"response": map[string]any{
							"url":     navURL,
							"status":  200,
							"headers": map[string]any{},
						},
					},
				})
				sendJSON(map[string]any{"sessionId": sessionID, "method": "Page.loadEventFired", "params": map[string]any{}})
			case "Runtime.evaluate":
				val := rawDOMExtraction{
					URL:   navURL,
					Title: "Example Title",
					Text:  strings.Repeat("Readable content line. ", 20),
				}
				if strings.Contains(navURL, "bing.com") {
					val.Links = []serpLink{{Title: "Bing Result", URL: "https://example.com/res", Snippet: "Snippet text"}}
				}
				sendJSON(map[string]any{
					"id": msg.ID,
					"result": map[string]any{
						"result": map[string]any{"value": val},
					},
				})
			}
		}
	}))
	defer srv.Close()

	pool := NewHeadlessPool(HeadlessOptions{
		MaxConcurrentPages: 2,
		IdleTimeout:        150 * time.Millisecond,
		OpenTimeout:        3 * time.Second,
		GoogleProbeTimeout: 120 * time.Millisecond,
		SettleDelay:        10 * time.Millisecond,
	})
	pool.instance = &headlessInstance{
		endpoint:          srv.URL,
		webSocketEndpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
		profileDir:        profileDir,
		stop:              stopInst,
		done:              doneCh,
	}

	// 1. Public page open succeeds and disposes its BrowserContext.
	openResp, err := pool.Open(context.Background(), "https://example.com/article")
	if err != nil {
		t.Fatalf("pool.Open() failed: %v", err)
	}
	if openResp.Signal != SignalOK || openResp.Channel != ChannelAnonymousHeadless || openResp.Title != "Example Title" {
		t.Fatalf("unexpected openResp: %+v", openResp)
	}

	// 2. Redirect to loopback is blocked via CDP Fetch.enable.
	_, err = pool.Open(context.Background(), "https://redirect.example/hop")
	if !errors.Is(err, ErrIntranetAddress) {
		t.Fatalf("redirect to loopback err = %v, want ErrIntranetAddress", err)
	}
	if failedRequests.Load() == 0 {
		t.Fatal("expected Fetch.failRequest to be invoked for loopback redirect")
	}

	// 3. Search falls back from timed-out Google to Bing.
	searchResp, err := pool.Search(context.Background(), SearchRequest{Query: "test query", Limit: 5})
	if err != nil {
		t.Fatalf("pool.Search() failed: %v", err)
	}
	if searchResp.Engine != "bing" || searchResp.Signal != SignalOK || len(searchResp.Results) != 1 || searchResp.Results[0].URL != "https://example.com/res" {
		t.Fatalf("unexpected searchResp: %+v", searchResp)
	}

	// 4. Concurrency pool caps simultaneous pages at MaxConcurrentPages=2.
	slowOpenEnabled.Store(true)
	maxSeenPages.Store(0)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, openErr := pool.Open(context.Background(), "https://example.com/concurrent"); openErr != nil {
				t.Errorf("concurrent Open failed: %v", openErr)
			}
		}()
	}
	wg.Wait()
	if maxSeenPages.Load() > 2 {
		t.Fatalf("max concurrent pages = %d, want <= 2", maxSeenPages.Load())
	}
	if disposedCount.Load() < 6 {
		t.Fatalf("disposed BrowserContexts = %d, expected >= 6", disposedCount.Load())
	}

	// 5. Idle timeout closes the headless browser and deletes its temp profile dir.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if browserClosed.Load() {
			if _, statErr := os.Stat(profileDir); os.IsNotExist(statErr) {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected idle timeout to close browser (%v) and delete profileDir (%s)", browserClosed.Load(), profileDir)
}

func TestWindowRunnerGuardsAndCleanup(t *testing.T) {
	withMockLookup(t, func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "public.example" {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return nil, errors.New("nxdomain")
	})
	withMockBrowserExec(t, "/fake/chrome")

	// 1. Desktop unavailable refuses cleanly without running browser.
	called := false
	unavailable := NewWindowRunner(WindowOptions{
		DesktopCheck: func([]string) error { return ErrDesktopUnavailable },
		ReadWindow: func(context.Context, string, string, string, []string, bool) (windowSnapshot, error) {
			called = true
			return windowSnapshot{}, nil
		},
	})
	if _, err := unavailable.Open(context.Background(), "https://public.example/page"); !errors.Is(err, ErrDesktopUnavailable) {
		t.Fatalf("expected ErrDesktopUnavailable, got %v", err)
	}
	if called {
		t.Fatal("ReadWindow must not be called when desktop is unavailable")
	}

	// 2. Intranet URL refused before launching window.
	var seenProfile string
	runner := NewWindowRunner(WindowOptions{
		DesktopCheck: func([]string) error { return nil },
		ReadWindow: func(_ context.Context, _, profileDir, targetURL string, _ []string, _ bool) (windowSnapshot, error) {
			seenProfile = profileDir
			if strings.Contains(targetURL, "evil-js-redirect") {
				return windowSnapshot{URL: "http://127.0.0.1/internal", Text: strings.Repeat("a", 300)}, nil
			}
			return windowSnapshot{
				URL:   targetURL,
				Title: "Window Page",
				Text:  strings.Repeat("Rendered zero-CDP content. ", 15),
			}, nil
		},
	})
	if _, err := runner.Open(context.Background(), "http://192.168.1.50/router"); !errors.Is(err, ErrIntranetAddress) {
		t.Fatalf("expected ErrIntranetAddress, got %v", err)
	}

	// 3. Public page succeeds and cleans up temp profile directory.
	resp, err := runner.Open(context.Background(), "https://public.example/page")
	if err != nil {
		t.Fatalf("runner.Open() failed: %v", err)
	}
	if resp.Channel != ChannelAnonymousWindow || resp.Signal != SignalOK {
		t.Fatalf("unexpected window OpenResponse: %+v", resp)
	}
	if seenProfile == "" {
		t.Fatal("expected profileDir to be created")
	}
	if _, statErr := os.Stat(seenProfile); !os.IsNotExist(statErr) {
		t.Fatalf("expected temp profileDir %s to be deleted, stat err: %v", seenProfile, statErr)
	}

	// 4. JS redirect landing on loopback is rejected.
	if _, err := runner.Open(context.Background(), "https://public.example/evil-js-redirect"); !errors.Is(err, ErrIntranetAddress) {
		t.Fatalf("expected ErrIntranetAddress for JS redirect to loopback, got %v", err)
	}
}

func TestBridgeAuthOriginAndEndpoints(t *testing.T) {
	withMockBrowserExec(t, "/fake/chrome")
	stateDir := t.TempDir()
	bridge, err := StartBridge(BridgeOptions{
		StateDirectory: stateDir,
		Window: NewWindowRunner(WindowOptions{
			DesktopCheck: func([]string) error { return ErrDesktopUnavailable },
		}),
	})
	if err != nil {
		t.Fatalf("StartBridge failed: %v", err)
	}

	cfgPath := bridge.ConfigPath()
	if cfgPath != filepath.Join(stateDir, "runtime", "web-access.json") {
		t.Fatalf("unexpected configPath: %s", cfgPath)
	}
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat web-access.json: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("web-access.json mode = %o, want 0600", info.Mode().Perm())
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read web-access.json: %v", err)
	}
	var cfg BridgeConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatalf("unmarshal web-access.json: %v", err)
	}
	if cfg.Version != 1 || !strings.HasPrefix(cfg.URL, "http://127.0.0.1:") || len(cfg.Token) != 64 {
		t.Fatalf("unexpected BridgeConfig: %+v", cfg)
	}

	client := &http.Client{Timeout: 5 * time.Second}

	// Missing token -> 401.
	resp, err := client.Get(cfg.URL + "/v1/web/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", resp.StatusCode)
	}

	// Origin header rejected even with valid token -> 403.
	req, _ := http.NewRequest(http.MethodGet, cfg.URL+"/v1/web/capabilities", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Origin", "https://evil.example")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("origin header status = %d, want 403", resp.StatusCode)
	}

	// Non-loopback Host header rejected even with valid token -> 403.
	req, _ = http.NewRequest(http.MethodGet, cfg.URL+"/v1/web/capabilities", nil)
	req.Host = "evil.example:8080"
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-loopback host status = %d, want 403", resp.StatusCode)
	}

	// Valid capabilities request -> 200.
	req, _ = http.NewRequest(http.MethodGet, cfg.URL+"/v1/web/capabilities", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var caps CapabilitiesResponse
	if err := json.NewDecoder(resp.Body).Decode(&caps); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !caps.BrowserInstalled || caps.DesktopAvailable {
		t.Fatalf("unexpected capabilities response (%d): %+v", resp.StatusCode, caps)
	}

	// Open intranet address -> 403 intranet_not_allowed.
	openReq, _ := http.NewRequest(http.MethodPost, cfg.URL+"/v1/web/open", bytes.NewBufferString(`{"url":"http://127.0.0.1:8080/"}`))
	openReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	openReq.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(openReq)
	if err != nil {
		t.Fatal(err)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&errBody)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || errBody.Error.Code != "intranet_not_allowed" {
		t.Fatalf("intranet open = (%d, %q), want (403, intranet_not_allowed)", resp.StatusCode, errBody.Error.Code)
	}

	// Search with empty query -> 400 invalid_input.
	searchReq, _ := http.NewRequest(http.MethodPost, cfg.URL+"/v1/web/search", bytes.NewBufferString(`{"query":"   "}`))
	searchReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	searchReq.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(searchReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty search status = %d, want 400", resp.StatusCode)
	}

	// Close removes web-access.json.
	if err := bridge.Close(); err != nil {
		t.Fatalf("bridge.Close() failed: %v", err)
	}
	if _, statErr := os.Stat(cfgPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected web-access.json to be removed on Close, stat err: %v", statErr)
	}
}
