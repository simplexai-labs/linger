package webaccess

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
)

const (
	defaultMaxConcurrentPages  = 3
	defaultHeadlessIdleTimeout = 2 * time.Minute
	defaultHeadlessOpenTimeout = 15 * time.Second
	defaultGoogleProbeTimeout  = 5 * time.Second
	defaultHeadlessStartLimit  = 15 * time.Second
	defaultHeadlessSettleDelay = 900 * time.Millisecond
	defaultSearchLimit         = 10
	maxSearchLimit             = 20
	// ChannelAnonymousHeadless names the anonymous CDP headless Chromium channel (CH2).
	ChannelAnonymousHeadless = "anonymous_headless"
	// ChannelAnonymousWindow names the anonymous zero-CDP real window channel (CH3).
	ChannelAnonymousWindow = "anonymous_window"
)

// SearchRequest holds parameters for a local anonymous web search.
type SearchRequest struct {
	Query       string   `json:"query"`
	Limit       int      `json:"limit,omitempty"`
	Recency     string   `json:"recency,omitempty"`
	Sites       []string `json:"sites,omitempty"`
	Channel     string   `json:"channel,omitempty"`
	Sources     []string `json:"sources,omitempty"`
	FreeSources []string `json:"free_sources,omitempty"`
	DeadlineMS  int      `json:"deadline_ms,omitempty"`
}

// SearchResult is one organic result extracted from a search engine page.
type SearchResult struct {
	Title      string `json:"title"`
	URL        string `json:"url"`
	Snippet    string `json:"snippet,omitempty"`
	Unresolved bool   `json:"-"`
}

// SearchResponse is returned by CH2/CH3 search operations.
type SearchResponse struct {
	Channel     string                `json:"channel"`
	Engine      string                `json:"engine"`
	EnginesUsed []string              `json:"engines_used,omitempty"`
	Engines     []EngineSearchOutcome `json:"engines,omitempty"`
	Query       string                `json:"query"`
	FinalURL    string                `json:"final_url,omitempty"`
	Signal      string                `json:"signal"`
	Results     []SearchResult        `json:"results"`
}

// OpenRequest holds parameters for a local anonymous page render.
type OpenRequest struct {
	URL     string `json:"url"`
	Channel string `json:"channel,omitempty"`
}

// OpenResponse is returned by CH2/CH3 page-open operations.
type OpenResponse struct {
	Channel    string `json:"channel"`
	URL        string `json:"url"`
	FinalURL   string `json:"final_url"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	Truncated  bool   `json:"truncated"`
	HTTPStatus int    `json:"http_status"`
	Signal     string `json:"signal"`
}

// HeadlessOptions configures HeadlessPool.
type HeadlessOptions struct {
	Environment            []string
	MaxConcurrentPages     int
	IdleTimeout            time.Duration
	OpenTimeout            time.Duration
	GoogleProbeTimeout     time.Duration
	SettleDelay            time.Duration
	MultiSearchGraceWindow time.Duration
	// SearchEngineURLs optionally overrides Google/Bing or any engine URL builder in tests.
	GoogleSearchURL func(req SearchRequest) string
	BingSearchURL   func(req SearchRequest) string
	EngineSearchURL func(engine string, req SearchRequest) string
}

type headlessInstance struct {
	endpoint          string
	webSocketEndpoint string
	profileDir        string
	stop              context.CancelFunc
	done              chan struct{}
	err               error
	closeOnce         sync.Once
}

// HeadlessPool supervises a single lazily-started anonymous headless Chromium
// browser with per-request isolated BrowserContexts, separate bounded open and
// search concurrency lanes (openSem up to MaxConcurrentPages, searchSem up to
// min(2, MaxConcurrentPages)), and automatic idle shutdown + temp profile deletion.
type HeadlessPool struct {
	opts      HeadlessOptions
	openSem   chan struct{}
	searchSem chan struct{}

	mu        sync.Mutex
	closed    bool
	active    int
	instance  *headlessInstance
	idleTimer *time.Timer
	startMu   sync.Mutex
}

// NewHeadlessPool creates an anonymous headless browser pool.
func NewHeadlessPool(opts HeadlessOptions) *HeadlessPool {
	if opts.MaxConcurrentPages <= 0 {
		opts.MaxConcurrentPages = defaultMaxConcurrentPages
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = defaultHeadlessIdleTimeout
	}
	if opts.OpenTimeout <= 0 {
		opts.OpenTimeout = defaultHeadlessOpenTimeout
	}
	if opts.GoogleProbeTimeout <= 0 {
		opts.GoogleProbeTimeout = defaultGoogleProbeTimeout
	}
	if opts.SettleDelay <= 0 {
		opts.SettleDelay = defaultHeadlessSettleDelay
	}
	if opts.MultiSearchGraceWindow <= 0 {
		opts.MultiSearchGraceWindow = multiSearchGraceWindow
	}
	if opts.GoogleSearchURL == nil {
		opts.GoogleSearchURL = buildGoogleSearchURL
	}
	if opts.BingSearchURL == nil {
		opts.BingSearchURL = buildBingSearchURL
	}
	if len(opts.Environment) == 0 {
		opts.Environment = os.Environ()
	}
	searchCap := min(maxConcurrentSearchPages, opts.MaxConcurrentPages)
	return &HeadlessPool{
		opts:      opts,
		openSem:   make(chan struct{}, opts.MaxConcurrentPages),
		searchSem: make(chan struct{}, searchCap),
	}
}

// BrowserAvailable reports whether a system Chrome/Edge/Chromium executable exists.
func (p *HeadlessPool) BrowserAvailable() bool {
	return discoverBrowserExecutable(p.opts.Environment) != ""
}

// Close shuts down any running headless browser and removes its throwaway profile.
func (p *HeadlessPool) Close() error {
	p.mu.Lock()
	p.closed = true
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	inst := p.instance
	p.instance = nil
	p.mu.Unlock()
	if inst != nil {
		inst.close()
	}
	return nil
}

func (p *HeadlessPool) acquire(ctx context.Context) (func(), error) {
	return p.acquireLane(ctx, p.openSem)
}

func (p *HeadlessPool) acquireSearch(ctx context.Context) (func(), error) {
	return p.acquireLane(ctx, p.searchSem)
}

func (p *HeadlessPool) acquireLane(ctx context.Context, lane chan struct{}) (func(), error) {
	select {
	case lane <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		<-lane
		return nil, errors.New("headless pool closed")
	}
	p.active++
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			p.active--
			if p.active == 0 && !p.closed && p.instance != nil {
				inst := p.instance
				p.idleTimer = time.AfterFunc(p.opts.IdleTimeout, func() {
					p.expireIdle(inst)
				})
			}
			p.mu.Unlock()
			<-lane
		})
	}, nil
}

func (p *HeadlessPool) expireIdle(target *headlessInstance) {
	p.mu.Lock()
	if p.closed || p.active > 0 || p.instance != target {
		p.mu.Unlock()
		return
	}
	p.instance = nil
	p.idleTimer = nil
	p.mu.Unlock()
	target.close()
}

func (p *HeadlessPool) ensureBrowser(ctx context.Context) (*headlessInstance, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("headless pool closed")
	}
	if p.instance != nil && p.instance.alive() {
		inst := p.instance
		p.mu.Unlock()
		return inst, nil
	}
	p.mu.Unlock()

	p.startMu.Lock()
	defer p.startMu.Unlock()

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("headless pool closed")
	}
	if p.instance != nil {
		if p.instance.alive() {
			inst := p.instance
			p.mu.Unlock()
			return inst, nil
		}
		stale := p.instance
		p.instance = nil
		p.mu.Unlock()
		stale.close()
	} else {
		p.mu.Unlock()
	}

	inst, err := startHeadlessBrowser(ctx, p.opts.Environment)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		inst.close()
		return nil, errors.New("headless pool closed")
	}
	p.instance = inst
	p.mu.Unlock()
	return inst, nil
}

func (i *headlessInstance) alive() bool {
	if i == nil {
		return false
	}
	select {
	case <-i.done:
		return false
	default:
		return true
	}
}

func (i *headlessInstance) close() {
	if i == nil {
		return
	}
	i.closeOnce.Do(func() {
		if i.alive() && i.webSocketEndpoint != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if sock, _, err := (&websocket.Dialer{HandshakeTimeout: time.Second}).DialContext(ctx, i.webSocketEndpoint, nil); err == nil { //nolint:bodyclose // gorilla/websocket documents no body close
				_ = sock.SetWriteDeadline(time.Now().Add(time.Second))
				_ = sock.WriteJSON(map[string]any{"id": 1, "method": "Browser.close"})
				_ = sock.Close()
			}
			select {
			case <-i.done:
			case <-ctx.Done():
			}
			cancel()
		}
		if i.stop != nil {
			i.stop()
		}
		select {
		case <-i.done:
		case <-time.After(5 * time.Second):
		}
		if i.profileDir != "" {
			_ = os.RemoveAll(i.profileDir)
		}
	})
}

// headlessBrowserArgs returns the Chromium launch flags for CH2 anonymous
// headless mode. It always uses an isolated throwaway profile and incognito
// mode so no user cookies or login state can ever enter the headless browser.
func headlessBrowserArgs(profileDir string) []string {
	args := []string{
		"--headless=new",
		"--user-data-dir=" + profileDir,
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--incognito",
		"--disable-extensions",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-mode",
		"--disable-gpu",
		"--mute-audio",
		"--use-mock-keychain",
		"--disable-blink-features=AutomationControlled",
		"--window-size=1280,900",
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--password-store=basic")
	}
	return append(args, "about:blank")
}

func startHeadlessBrowser(ctx context.Context, env []string) (*headlessInstance, error) {
	executable := discoverBrowserExecutable(env)
	if executable == "" {
		return nil, ErrBrowserUnavailable
	}
	profileDir, err := createAnonymousProfileDir(executable, env, "linger-web-headless")
	if err != nil {
		return nil, fmt.Errorf("create headless profile directory: %w", err)
	}
	portFile := filepath.Join(profileDir, "DevToolsActivePort")
	args := headlessBrowserArgs(profileDir)
	cmd := exec.Command(executable, args...)
	cmd.Env = env
	if runtime.GOOS == "linux" {
		cmd.Env = withoutEnvKey(env, "DBUS_SESSION_BUS_ADDRESS")
	}
	procCtx, stop := context.WithCancel(context.Background())
	inst := &headlessInstance{
		profileDir: profileDir,
		stop:       stop,
		done:       make(chan struct{}),
	}
	go func() {
		inst.err = process.RunWindowed(procCtx, cmd, time.Second)
		close(inst.done)
	}()

	readyCtx, cancel := context.WithTimeout(ctx, defaultHeadlessStartLimit)
	defer cancel()
	for {
		select {
		case <-inst.done:
			inst.close()
			return nil, fmt.Errorf("%w: headless browser exited before opening DevTools port", ErrBrowserUnavailable)
		default:
		}
		if data, readErr := os.ReadFile(portFile); readErr == nil && len(data) < 4096 {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) >= 2 && strings.HasPrefix(strings.TrimSpace(lines[1]), "/devtools/browser/") {
				port, parseErr := strconv.Atoi(strings.TrimSpace(lines[0]))
				if parseErr == nil && port > 0 && port < 65536 {
					inst.endpoint = fmt.Sprintf("http://127.0.0.1:%d", port)
					inst.webSocketEndpoint = fmt.Sprintf("ws://127.0.0.1:%d%s", port, strings.TrimSpace(lines[1]))
					req, _ := http.NewRequestWithContext(readyCtx, http.MethodGet, inst.endpoint+"/json/version", nil)
					resp, reqErr := (&http.Client{Timeout: time.Second}).Do(req)
					if reqErr == nil {
						_ = resp.Body.Close()
						if resp.StatusCode == http.StatusOK {
							return inst, nil
						}
					}
				}
			}
		}
		select {
		case <-readyCtx.Done():
			inst.close()
			return nil, fmt.Errorf("%w: headless browser did not become ready: %w", ErrBrowserUnavailable, readyCtx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Open renders a single public URL inside a fresh isolated headless
// BrowserContext and classifies structured page signals.
func (p *HeadlessPool) Open(ctx context.Context, rawURL string) (OpenResponse, error) {
	validated, err := ValidatePublicURL(ctx, rawURL)
	if err != nil {
		return OpenResponse{}, err
	}
	openCtx, cancel := context.WithTimeout(ctx, p.opts.OpenTimeout)
	defer cancel()

	release, err := p.acquire(openCtx)
	if err != nil {
		return OpenResponse{}, err
	}
	defer release()

	inst, err := p.ensureBrowser(openCtx)
	if err != nil {
		return OpenResponse{}, err
	}
	obs, err := p.navigateAndExtract(openCtx, inst, validated.String(), openPageExtractJS)
	if err != nil {
		return OpenResponse{}, err
	}
	body, truncated := truncateBody(obs.Text)
	obs.Text = body
	signal := ClassifyPage(obs)
	finalURL := obs.URL
	if finalURL == "" {
		finalURL = validated.String()
	}
	return OpenResponse{
		Channel:    ChannelAnonymousHeadless,
		URL:        validated.String(),
		FinalURL:   finalURL,
		Title:      strings.TrimSpace(obs.Title),
		Text:       body,
		Truncated:  truncated,
		HTTPStatus: obs.HTTPStatus,
		Signal:     signal,
	}, nil
}

// Search queries Google first (5s reachability timeout) and falls back to Bing
// if Google is unreachable or blocked in headless mode.
func (p *HeadlessPool) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	req = normalizeSearchRequest(req)
	if req.Query == "" {
		return SearchResponse{}, errors.New("query is required")
	}
	searchCtx, cancel := context.WithTimeout(ctx, p.opts.OpenTimeout)
	defer cancel()

	release, err := p.acquireSearch(searchCtx)
	if err != nil {
		return SearchResponse{}, err
	}
	defer release()

	inst, err := p.ensureBrowser(searchCtx)
	if err != nil {
		return SearchResponse{}, err
	}

	googleURL := p.opts.GoogleSearchURL(req)
	googleCtx, googleCancel := context.WithTimeout(searchCtx, p.opts.GoogleProbeTimeout)
	googleResp, googleErr := p.searchOnEngine(googleCtx, inst, "google", googleURL, req)
	googleCancel()
	if googleErr == nil && googleResp.Signal == SignalOK {
		return googleResp, nil
	}
	if googleErr != nil {
		slog.Debug("webaccess.headless.google_fallback_bing", "error", googleErr)
	}

	// Fall back to Bing when Google is unreachable, timed out, or returned a
	// headless captcha challenge.
	bingURL := p.opts.BingSearchURL(req)
	bingResp, bingErr := p.searchOnEngine(searchCtx, inst, "bing", bingURL, req)
	if bingErr != nil {
		if googleErr == nil {
			return googleResp, nil
		}
		return SearchResponse{}, fmt.Errorf("search failed on google (%w) and bing (%w)", googleErr, bingErr)
	}
	return bingResp, nil
}

// searchSingleEngine runs a single named search engine in the dedicated search
// semaphore lane so concurrent searches never starve page-open requests.
func (p *HeadlessPool) searchSingleEngine(ctx context.Context, engine string, req SearchRequest) (SearchResponse, error) {
	targetURL := buildEngineSearchURL(p.opts, engine, req)
	if targetURL == "" {
		return SearchResponse{}, fmt.Errorf("unsupported search engine %q", engine)
	}
	release, err := p.acquireSearch(ctx)
	if err != nil {
		return SearchResponse{}, err
	}
	defer release()

	inst, err := p.ensureBrowser(ctx)
	if err != nil {
		return SearchResponse{}, err
	}
	return p.searchOnEngine(ctx, inst, engine, targetURL, req)
}

func (p *HeadlessPool) searchOnEngine(ctx context.Context, inst *headlessInstance, engine, targetURL string, req SearchRequest) (SearchResponse, error) {
	if _, err := ValidatePublicURL(ctx, targetURL); err != nil {
		return SearchResponse{}, err
	}
	obs, links, err := p.navigateAndExtractSERP(ctx, inst, targetURL)
	if err != nil {
		return SearchResponse{}, err
	}
	signal := ClassifySERP(obs)
	results := extractSERPResults(engine, links, req.Limit)
	finalURL := obs.URL
	if finalURL == "" {
		finalURL = targetURL
	}
	return SearchResponse{
		Channel:  ChannelAnonymousHeadless,
		Engine:   engine,
		Query:    req.Query,
		FinalURL: finalURL,
		Signal:   signal,
		Results:  results,
	}, nil
}

type rawDOMExtraction struct {
	URL              string     `json:"url"`
	Title            string     `json:"title"`
	Text             string     `json:"text"`
	HasPasswordInput bool       `json:"has_password_input"`
	IframeURLs       []string   `json:"iframe_urls"`
	Links            []serpLink `json:"links"`
}

type serpLink struct {
	Title      string `json:"title"`
	URL        string `json:"url"`
	Snippet    string `json:"snippet"`
	Unresolved bool   `json:"unresolved,omitempty"`
}

func (p *HeadlessPool) navigateAndExtract(ctx context.Context, inst *headlessInstance, targetURL, script string) (PageObservation, error) {
	obs, _, err := p.runIsolatedPage(ctx, inst, targetURL, script)
	return obs, err
}

func (p *HeadlessPool) navigateAndExtractSERP(ctx context.Context, inst *headlessInstance, targetURL string) (PageObservation, []serpLink, error) {
	return p.runIsolatedPage(ctx, inst, targetURL, serpExtractJS)
}

func (p *HeadlessPool) runIsolatedPage(ctx context.Context, inst *headlessInstance, targetURL, extractScript string) (PageObservation, []serpLink, error) {
	client, err := dialCDP(ctx, inst.webSocketEndpoint)
	if err != nil {
		return PageObservation{}, nil, err
	}
	defer client.close()

	rawCtx, err := client.call(ctx, "", "Target.createBrowserContext", map[string]any{"disposeOnDetach": true})
	if err != nil {
		return PageObservation{}, nil, err
	}
	var ctxResp struct {
		BrowserContextID string `json:"browserContextId"`
	}
	if err := json.Unmarshal(rawCtx, &ctxResp); err != nil || ctxResp.BrowserContextID == "" {
		return PageObservation{}, nil, errors.New("cdp createBrowserContext returned empty id")
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = client.call(cleanupCtx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": ctxResp.BrowserContextID})
		cancel()
	}()

	rawTarget, err := client.call(ctx, "", "Target.createTarget", map[string]any{
		"url":              "about:blank",
		"browserContextId": ctxResp.BrowserContextID,
	})
	if err != nil {
		return PageObservation{}, nil, err
	}
	var targetResp struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(rawTarget, &targetResp); err != nil || targetResp.TargetID == "" {
		return PageObservation{}, nil, errors.New("cdp createTarget returned empty targetId")
	}

	rawAttach, err := client.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": targetResp.TargetID,
		"flatten":  true,
	})
	if err != nil {
		return PageObservation{}, nil, err
	}
	var attachResp struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(rawAttach, &attachResp); err != nil || attachResp.SessionID == "" {
		return PageObservation{}, nil, errors.New("cdp attachToTarget returned empty sessionId")
	}
	sessionID := attachResp.SessionID

	if _, err := client.call(ctx, sessionID, "Page.enable", nil); err != nil {
		return PageObservation{}, nil, err
	}
	if _, err := client.call(ctx, sessionID, "Network.enable", nil); err != nil {
		return PageObservation{}, nil, err
	}
	if _, err := client.call(ctx, sessionID, "Fetch.enable", map[string]any{
		"patterns": []map[string]any{{"urlPattern": "*", "requestStage": "Request"}},
	}); err != nil {
		return PageObservation{}, nil, err
	}

	guard := newCDPPageGuard()
	docResp := newCDPDocResponse(targetResp.TargetID)

	eventCtx, cancelEvents := context.WithCancel(ctx)
	defer cancelEvents()
	go func() {
		for {
			select {
			case <-eventCtx.Done():
				return
			case <-client.done:
				return
			case ev := <-client.events:
				if ev.SessionID != sessionID {
					continue
				}
				switch ev.Method {
				case "Fetch.requestPaused":
					var paused struct {
						RequestID    string `json:"requestId"`
						FrameID      string `json:"frameId"`
						ResourceType string `json:"resourceType"`
						Request      struct {
							URL string `json:"url"`
						} `json:"request"`
					}
					if json.Unmarshal(ev.Params, &paused) != nil || paused.RequestID == "" {
						continue
					}
					isMainDoc := paused.ResourceType == "Document" && (paused.FrameID == "" || paused.FrameID == targetResp.TargetID)
					reqID := paused.RequestID
					reqURL := paused.Request.URL
					go func() {
						if checkErr := guard.checkURL(eventCtx, reqURL, isMainDoc); checkErr != nil {
							_, _ = client.call(eventCtx, sessionID, "Fetch.failRequest", map[string]any{
								"requestId":   reqID,
								"errorReason": "BlockedByClient",
							})
						} else {
							_, _ = client.call(eventCtx, sessionID, "Fetch.continueRequest", map[string]any{
								"requestId": reqID,
							})
						}
					}()
				case "Network.responseReceived":
					var rec struct {
						FrameID  string `json:"frameId"`
						Type     string `json:"type"`
						Response struct {
							URL     string         `json:"url"`
							Status  int            `json:"status"`
							Headers map[string]any `json:"headers"`
						} `json:"response"`
					}
					if json.Unmarshal(ev.Params, &rec) == nil {
						docResp.recordResponse(rec.FrameID, rec.Type, rec.Response.URL, rec.Response.Status, rec.Response.Headers)
					}
				case "Page.loadEventFired":
					docResp.markLoaded()
				}
			}
		}
	}()

	rawNav, err := client.call(ctx, sessionID, "Page.navigate", map[string]any{"url": targetURL})
	if err != nil {
		if blockErr := guard.documentBlockError(); blockErr != nil {
			return PageObservation{}, nil, blockErr
		}
		return PageObservation{}, nil, err
	}
	var navResp struct {
		FrameID   string `json:"frameId"`
		ErrorText string `json:"errorText"`
	}
	if json.Unmarshal(rawNav, &navResp) == nil && navResp.ErrorText != "" {
		if blockErr := guard.documentBlockError(); blockErr != nil {
			return PageObservation{}, nil, blockErr
		}
		return PageObservation{}, nil, fmt.Errorf("navigation failed: %s", navResp.ErrorText)
	}

	// Wait for loadEventFired while reserving at least 1s for DOM extraction.
	waitDeadline := time.Now().Add(p.opts.OpenTimeout)
	if dl, ok := ctx.Deadline(); ok {
		waitDeadline = dl.Add(-1 * time.Second)
	}
	if waitFor := time.Until(waitDeadline); waitFor > 0 {
		timer := time.NewTimer(waitFor)
		select {
		case <-docResp.loadFired:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			if blockErr := guard.documentBlockError(); blockErr != nil {
				return PageObservation{}, nil, blockErr
			}
			return PageObservation{}, nil, ctx.Err()
		}
	}
	if blockErr := guard.documentBlockError(); blockErr != nil {
		return PageObservation{}, nil, blockErr
	}

	// Brief settle window for client-rendered SPAs if budget permits.
	if p.opts.SettleDelay > 0 {
		settleFor := p.opts.SettleDelay
		if dl, ok := ctx.Deadline(); ok {
			if remaining := time.Until(dl) - 1500*time.Millisecond; remaining < settleFor {
				settleFor = remaining
			}
		}
		if settleFor > 0 {
			timer := time.NewTimer(settleFor)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
		}
	}
	if blockErr := guard.documentBlockError(); blockErr != nil {
		return PageObservation{}, nil, blockErr
	}

	evalCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		evalCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	}
	rawEval, err := client.call(evalCtx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    extractScript,
		"returnByValue": true,
		"awaitPromise":  false,
	})
	if err != nil {
		return PageObservation{}, nil, err
	}
	var evalResp struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(rawEval, &evalResp); err != nil {
		return PageObservation{}, nil, err
	}
	if evalResp.ExceptionDetails != nil {
		return PageObservation{}, nil, fmt.Errorf("page extraction error: %s", evalResp.ExceptionDetails.Text)
	}
	var extracted rawDOMExtraction
	if len(evalResp.Result.Value) > 0 {
		_ = json.Unmarshal(evalResp.Result.Value, &extracted)
	}
	status, wwwAuth, cfChallenge, respURL := docResp.snapshot()
	finalURL := strings.TrimSpace(extracted.URL)
	if finalURL == "" || finalURL == "about:blank" {
		finalURL = respURL
	}
	obs := PageObservation{
		URL:                  finalURL,
		Title:                extracted.Title,
		Text:                 extracted.Text,
		HTTPStatus:           status,
		WWWAuthenticate:      wwwAuth,
		CFMitigatedChallenge: cfChallenge,
		HasPasswordInput:     extracted.HasPasswordInput,
		IframeURLs:           extracted.IframeURLs,
	}
	return obs, extracted.Links, nil
}

func normalizeSearchRequest(req SearchRequest) SearchRequest {
	req.Query = strings.TrimSpace(req.Query)
	if req.Limit <= 0 {
		req.Limit = defaultSearchLimit
	}
	if req.Limit > maxSearchLimit {
		req.Limit = maxSearchLimit
	}
	req.Recency = strings.ToLower(strings.TrimSpace(req.Recency))
	var cleanSites []string
	for _, s := range req.Sites {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://"))
		trimmed = strings.TrimSuffix(trimmed, "/")
		if trimmed != "" {
			cleanSites = append(cleanSites, trimmed)
		}
	}
	req.Sites = cleanSites
	return req
}

func formatScopedQuery(query string, sites []string) string {
	if len(sites) == 0 {
		return query
	}
	parts := make([]string, 0, len(sites))
	for _, s := range sites {
		parts = append(parts, "site:"+s)
	}
	if len(parts) == 1 {
		return query + " " + parts[0]
	}
	return query + " (" + strings.Join(parts, " OR ") + ")"
}

func buildGoogleSearchURL(req SearchRequest) string {
	q := url.Values{}
	q.Set("q", formatScopedQuery(req.Query, req.Sites))
	q.Set("num", strconv.Itoa(min(max(req.Limit, 1), maxSearchLimit)))
	q.Set("hl", "en")
	q.Set("pws", "0")
	switch req.Recency {
	case "day":
		q.Set("tbs", "qdr:d")
	case "week":
		q.Set("tbs", "qdr:w")
	case "month":
		q.Set("tbs", "qdr:m")
	case "year":
		q.Set("tbs", "qdr:y")
	}
	return "https://www.google.com/search?" + q.Encode()
}

func buildBingSearchURL(req SearchRequest) string {
	q := url.Values{}
	q.Set("q", formatScopedQuery(req.Query, req.Sites))
	q.Set("count", strconv.Itoa(min(max(req.Limit, 1), maxSearchLimit)))
	q.Set("setlang", "en")
	switch req.Recency {
	case "day":
		q.Set("filters", `ex1:"ez1"`)
	case "week":
		q.Set("filters", `ex1:"ez2"`)
	case "month":
		q.Set("filters", `ex1:"ez3"`)
	case "year":
		q.Set("filters", `ex1:"ez5_19700101_99991231"`)
	}
	return "https://www.bing.com/search?" + q.Encode()
}

// unwrapSearchResultURL resolves Google /url?q=... and Bing /ck/a?...u=a1...
// redirect wrappers back to their canonical destination URL.
func unwrapSearchResultURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if (host == "www.google.com" || host == "google.com" || strings.HasPrefix(host, "www.google.")) && parsed.Path == "/url" {
		if target := strings.TrimSpace(parsed.Query().Get("q")); target != "" {
			return unwrapSearchResultURL(target)
		}
		if target := strings.TrimSpace(parsed.Query().Get("url")); target != "" {
			return unwrapSearchResultURL(target)
		}
		return ""
	}
	if (host == "www.bing.com" || host == "bing.com") && strings.HasPrefix(parsed.Path, "/ck/a") {
		if encoded := strings.TrimSpace(parsed.Query().Get("u")); strings.HasPrefix(encoded, "a1") && len(encoded) > 2 {
			rawPayload := encoded[2:]
			decoded, decErr := base64.RawURLEncoding.DecodeString(rawPayload)
			if decErr != nil {
				decoded, decErr = base64.URLEncoding.DecodeString(rawPayload)
			}
			if decErr == nil {
				return unwrapSearchResultURL(string(decoded))
			}
		}
	}
	if (host == "r.search.yahoo.com" || strings.HasSuffix(host, ".search.yahoo.com")) && strings.Contains(parsed.RawPath+parsed.Path, "/RU=") {
		rawPath := parsed.EscapedPath()
		if idx := strings.Index(rawPath, "/RU="); idx >= 0 {
			rest := rawPath[idx+4:]
			if end := strings.Index(rest, "/"); end >= 0 {
				rest = rest[:end]
			}
			if decoded, decErr := url.QueryUnescape(rest); decErr == nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(decoded)), "http") {
				return unwrapSearchResultURL(decoded)
			}
		}
	}
	return parsed.String()
}

func isSearchEngineInternalURL(engine, rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return true
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return true
	}
	if engine == "google" {
		if host == "google.com" || host == "www.google.com" || strings.HasSuffix(host, ".google.com") || strings.HasPrefix(host, "www.google.") || host == "gstatic.com" || strings.HasSuffix(host, ".gstatic.com") {
			// Allow docs/cloud/developers/etc.? Keep common search/account chrome filtered.
			switch host {
			case "www.google.com", "google.com", "accounts.google.com", "support.google.com", "policies.google.com", "maps.google.com", "translate.google.com", "webcache.googleusercontent.com", "consent.google.com":
				return true
			}
			if strings.HasPrefix(host, "www.google.") || strings.HasPrefix(host, "sorry.google.") {
				return true
			}
		}
	}
	if engine == "bing" {
		switch host {
		case "www.bing.com", "bing.com", "go.microsoft.com", "login.live.com", "cc.bingj.com", "cn.bing.com":
			return true
		}
	}
	if engine == "baidu" {
		switch host {
		case "www.baidu.com", "baidu.com", "passport.baidu.com", "wappass.baidu.com", "help.baidu.com", "ir.baidu.com":
			// Preserve opaque Baidu result redirects (/link?url=...) when DOM
			// resolution via the mu attribute is unavailable.
			if (host == "www.baidu.com" || host == "baidu.com") && strings.HasPrefix(parsed.Path, "/link") {
				return false
			}
			return true
		}
	}
	if engine == "brave_web" {
		switch host {
		case "search.brave.com", "brave.com", "www.brave.com", "account.brave.com":
			return true
		}
	}
	if engine == "sogou" {
		switch host {
		case "www.sogou.com", "sogou.com", "account.sogou.com", "help.sogou.com":
			if (host == "www.sogou.com" || host == "sogou.com") && strings.HasPrefix(parsed.Path, "/link") {
				return false
			}
			return true
		}
	}
	if engine == "yahoo" {
		switch host {
		case "search.yahoo.com", "www.yahoo.com", "yahoo.com", "login.yahoo.com", "guce.yahoo.com", "consent.yahoo.com", "help.yahoo.com":
			return true
		}
		if strings.HasSuffix(host, ".search.yahoo.com") && host != "r.search.yahoo.com" {
			return true
		}
	}
	if engine == "yandex" {
		switch host {
		case "yandex.com", "www.yandex.com", "yandex.ru", "www.yandex.ru", "passport.yandex.com", "passport.yandex.ru", "ya.ru":
			return true
		}
	}
	return false
}

func extractSERPResults(engine string, links []serpLink, limit int) []SearchResult {
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	seen := make(map[string]bool, limit)
	results := make([]SearchResult, 0, min(len(links), limit))
	for _, item := range links {
		resolved := unwrapSearchResultURL(item.URL)
		if resolved == "" || isSearchEngineInternalURL(engine, resolved) {
			continue
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			continue
		}
		unresolved := item.Unresolved || isOpaqueRedirectURL(resolved)
		if !unresolved && seen[resolved] {
			continue
		}
		if !unresolved {
			seen[resolved] = true
		}
		results = append(results, SearchResult{
			Title:      title,
			URL:        resolved,
			Snippet:    strings.TrimSpace(item.Snippet),
			Unresolved: unresolved,
		})
		if len(results) >= limit {
			break
		}
	}
	return results
}

const openPageExtractJS = `(() => {
  const isVisible = (el) => {
    if (!el) return false;
    const style = window.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.opacity === '0') return false;
    const rects = el.getClientRects();
    return rects && rects.length > 0 && (el.offsetWidth > 0 || el.offsetHeight > 0 || rects[0].width > 0);
  };
  const hasPasswordInput = Array.from(document.querySelectorAll('input[type="password"]')).some(isVisible);
  const iframeURLs = Array.from(document.querySelectorAll('iframe[src]'))
    .map((f) => f.src || f.getAttribute('src') || '')
    .filter(Boolean);
  const root = document.querySelector('main, article, [role="main"]') || document.body;
  let text = '';
  if (root) {
    const clone = root.cloneNode(true);
    clone.querySelectorAll('script, style, noscript, svg, template').forEach((n) => n.remove());
    text = (clone.innerText || clone.textContent || '').replace(/\r/g, '').replace(/\n{3,}/g, '\n\n').trim();
  }
  return {
    url: location.href,
    title: document.title || '',
    text,
    has_password_input: hasPasswordInput,
    iframe_urls: iframeURLs,
    links: []
  };
})()`

const serpExtractJS = `(() => {
  const isVisible = (el) => {
    if (!el) return false;
    const style = window.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden') return false;
    return el.getClientRects().length > 0;
  };
  const hasPasswordInput = Array.from(document.querySelectorAll('input[type="password"]')).some(isVisible);
  const iframeURLs = Array.from(document.querySelectorAll('iframe[src]'))
    .map((f) => f.src || f.getAttribute('src') || '')
    .filter(Boolean);
  const links = [];
  const host = (location.hostname || '').toLowerCase();
  if (host.includes('bing.')) {
    document.querySelectorAll('li.b_algo').forEach((item) => {
      const a = item.querySelector('h2 a[href]');
      if (!a) return;
      const snippetEl = item.querySelector('.b_caption p, .b_algoSlug, p');
      links.push({
        title: (a.innerText || a.textContent || '').trim(),
        url: a.href || '',
        snippet: snippetEl ? (snippetEl.innerText || snippetEl.textContent || '').trim() : ''
      });
    });
  } else if (host.includes('baidu.com')) {
    document.querySelectorAll('#content_left .result, #content_left .c-container').forEach((item) => {
      const a = item.querySelector('h3 a[href], .t a[href]');
      if (!a) return;
      const mu = (item.getAttribute('mu') || '').trim();
      const rawUrl = mu && /^https?:\/\//i.test(mu) ? mu : (a.href || '');
      const unresolved = !(mu && /^https?:\/\//i.test(mu)) && /baidu\.com\/link/i.test(rawUrl);
      const snippetEl = item.querySelector('.content-right_8Zs40, .c-abstract, .c-span-last, [class*="content-right"]');
      links.push({
        title: (a.innerText || a.textContent || '').trim(),
        url: rawUrl,
        snippet: snippetEl ? (snippetEl.innerText || snippetEl.textContent || '').trim() : '',
        unresolved
      });
    });
  } else if (host.includes('search.brave.com')) {
    document.querySelectorAll('#results .snippet[data-type="web"], #results [data-type="web"], .result-wrapper').forEach((item) => {
      const a = item.querySelector('a[href]');
      if (!a) return;
      const titleEl = item.querySelector('.title, .heading-serpresult, h2, h3') || a;
      const snippetEl = item.querySelector('.snippet-description, .snippet-content, p');
      links.push({
        title: (titleEl.innerText || titleEl.textContent || '').trim(),
        url: a.href || '',
        snippet: snippetEl ? (snippetEl.innerText || snippetEl.textContent || '').trim() : ''
      });
    });
  } else if (host.includes('sogou.com')) {
    document.querySelectorAll('.results .vrwrap, .results .rb').forEach((item) => {
      const a = item.querySelector('h3 a[href], .vr-title a[href], .pt a[href]');
      if (!a) return;
      const dataUrl = (a.getAttribute('data-url') || item.getAttribute('data-url') || '').trim();
      const rawUrl = dataUrl && /^https?:\/\//i.test(dataUrl) ? dataUrl : (a.href || '');
      const unresolved = !(dataUrl && /^https?:\/\//i.test(dataUrl)) && /sogou\.com\/link/i.test(rawUrl);
      const snippetEl = item.querySelector('.star-wiki, .space-txt, .ft, p');
      links.push({
        title: (a.innerText || a.textContent || '').trim(),
        url: rawUrl,
        snippet: snippetEl ? (snippetEl.innerText || snippetEl.textContent || '').trim() : '',
        unresolved
      });
    });
  } else if (host.includes('search.yahoo.com')) {
    document.querySelectorAll('#web ol li div.dd.algo, #web ol li div.algo, div.dd.algo').forEach((item) => {
      const a = item.querySelector('h3.title a[href], h3 a[href], a.ac-algo[href]');
      if (!a) return;
      const snippetEl = item.querySelector('.compText, .compText p, p');
      links.push({
        title: (a.innerText || a.textContent || '').trim(),
        url: a.href || '',
        snippet: snippetEl ? (snippetEl.innerText || snippetEl.textContent || '').trim() : ''
      });
    });
  } else if (host.includes('yandex.')) {
    document.querySelectorAll('li.serp-item').forEach((item) => {
      const a = item.querySelector('h2 a[href], a.OrganicTitle-Link[href], a.Link[href]');
      if (!a) return;
      const titleEl = item.querySelector('h2, .OrganicTitleContentSpan') || a;
      const snippetEl = item.querySelector('.OrganicTextContentSpan, .TextContainer, .organic__text');
      links.push({
        title: (titleEl.innerText || titleEl.textContent || '').trim(),
        url: a.href || '',
        snippet: snippetEl ? (snippetEl.innerText || snippetEl.textContent || '').trim() : ''
      });
    });
  } else {
    const container = document.querySelector('#search, #rso') || document.body;
    if (container) {
      container.querySelectorAll('a[href]').forEach((a) => {
        const h3 = a.querySelector('h3');
        if (!h3) return;
        const block = a.closest('.g, .MjjYud, [data-hveid]') || a.parentElement;
        let snippet = '';
        if (block) {
          const snipEl = block.querySelector('[data-sncf], .VwiC3b, [style*="-webkit-line-clamp"]');
          if (snipEl) snippet = (snipEl.innerText || snipEl.textContent || '').trim();
        }
        links.push({
          title: (h3.innerText || h3.textContent || '').trim(),
          url: a.href || '',
          snippet
        });
      });
    }
  }
  const text = document.body ? (document.body.innerText || '').trim().slice(0, 4000) : '';
  return {
    url: location.href,
    title: document.title || '',
    text,
    has_password_input: hasPasswordInput,
    iframe_urls: iframeURLs,
    links
  };
})()`
