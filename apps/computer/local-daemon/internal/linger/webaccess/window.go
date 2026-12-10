package webaccess

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultWindowOpenTimeout   = 30 * time.Second
	defaultWindowGoogleTimeout = 5 * time.Second
)

// WindowOptions configures WindowRunner (CH3 anonymous zero-CDP real window).
type WindowOptions struct {
	Environment        []string
	OpenTimeout        time.Duration
	GoogleProbeTimeout time.Duration
	GoogleSearchURL    func(req SearchRequest) string
	BingSearchURL      func(req SearchRequest) string
	DesktopCheck       func(env []string) error
	ReadWindow         func(ctx context.Context, executable, profileDir, targetURL string, env []string, isSERP bool) (windowSnapshot, error)
}

type windowSnapshot struct {
	URL              string     `json:"url"`
	Title            string     `json:"title"`
	Text             string     `json:"text"`
	HasPasswordInput bool       `json:"has_password_input"`
	IframeURLs       []string   `json:"iframe_urls"`
	Links            []serpLink `json:"links"`
}

// WindowRunner executes CH3 anonymous page opens and searches in a real
// desktop browser window with zero CDP flags, throwaway blank profile, and
// serialized single-window concurrency.
type WindowRunner struct {
	opts   WindowOptions
	sem    chan struct{}
	mu     sync.Mutex
	closed bool
}

// NewWindowRunner creates an anonymous zero-CDP window runner.
func NewWindowRunner(opts WindowOptions) *WindowRunner {
	if opts.OpenTimeout <= 0 {
		opts.OpenTimeout = defaultWindowOpenTimeout
	}
	if opts.GoogleProbeTimeout <= 0 {
		opts.GoogleProbeTimeout = defaultWindowGoogleTimeout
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
	if opts.DesktopCheck == nil {
		opts.DesktopCheck = checkDesktopAvailable
	}
	if opts.ReadWindow == nil {
		opts.ReadWindow = openAndReadAnonymousWindow
	}
	return &WindowRunner{
		opts: opts,
		sem:  make(chan struct{}, 1),
	}
}

// DesktopAvailable reports whether an interactive desktop session is ready.
func (w *WindowRunner) DesktopAvailable() bool {
	return w.opts.DesktopCheck(w.opts.Environment) == nil
}

// Close prevents new anonymous window runs from starting.
func (w *WindowRunner) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	return nil
}

func (w *WindowRunner) acquire(ctx context.Context) (func(), error) {
	select {
	case w.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		<-w.sem
		return nil, errors.New("window runner closed")
	}
	w.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { <-w.sem }) }, nil
}

// anonymousWindowBrowserArgs builds the real-window Chromium launch flags for
// CH3. It MUST NEVER include --remote-debugging-port or --remote-debugging-pipe.
func anonymousWindowBrowserArgs(profileDir, targetURL string) []string {
	args := []string{
		"--user-data-dir=" + profileDir,
		"--force-renderer-accessibility",
		"--incognito",
		"--disable-extensions",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
		"--disable-background-timer-throttling",
		"--disable-features=Translate",
		"--mute-audio",
		"--use-mock-keychain",
		"--window-size=1280,900",
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--password-store=basic")
	}
	return append(args, "--new-window", targetURL)
}

// Open opens a single public URL in a throwaway zero-CDP browser window,
// reads rendered text and structured signals via the OS accessibility tree,
// closes the window, and removes the temporary profile.
func (w *WindowRunner) Open(ctx context.Context, rawURL string) (OpenResponse, error) {
	if err := w.opts.DesktopCheck(w.opts.Environment); err != nil {
		return OpenResponse{}, err
	}
	validated, err := PreflightPublicRedirects(ctx, rawURL, defaultMaxRedirects)
	if err != nil {
		return OpenResponse{}, err
	}
	executable := discoverBrowserExecutable(w.opts.Environment)
	if executable == "" {
		return OpenResponse{}, ErrBrowserUnavailable
	}
	openCtx, cancel := context.WithTimeout(ctx, w.opts.OpenTimeout)
	defer cancel()

	release, err := w.acquire(openCtx)
	if err != nil {
		return OpenResponse{}, err
	}
	defer release()

	profileDir, err := createAnonymousProfileDir(executable, w.opts.Environment, "linger-web-win")
	if err != nil {
		return OpenResponse{}, fmt.Errorf("create anonymous window profile: %w", err)
	}
	defer func() { _ = os.RemoveAll(profileDir) }()

	snap, err := w.opts.ReadWindow(openCtx, executable, profileDir, validated.String(), w.opts.Environment, false)
	if err != nil {
		return OpenResponse{}, err
	}
	if snap.URL != "" {
		if _, checkErr := ValidatePublicURL(openCtx, snap.URL); checkErr != nil {
			if errors.Is(checkErr, ErrIntranetAddress) || errors.Is(checkErr, ErrInvalidURL) {
				return OpenResponse{}, checkErr
			}
		}
	}
	body, truncated := truncateBody(snap.Text)
	finalURL := strings.TrimSpace(snap.URL)
	if finalURL == "" {
		finalURL = validated.String()
	}
	obs := PageObservation{
		URL:              finalURL,
		Title:            snap.Title,
		Text:             body,
		HasPasswordInput: snap.HasPasswordInput,
		IframeURLs:       snap.IframeURLs,
	}
	return OpenResponse{
		Channel:    ChannelAnonymousWindow,
		URL:        validated.String(),
		FinalURL:   finalURL,
		Title:      strings.TrimSpace(snap.Title),
		Text:       body,
		Truncated:  truncated,
		HTTPStatus: 200,
		Signal:     ClassifyPage(obs),
	}, nil
}

// Search performs a zero-CDP anonymous real-window search (Google first when
// reachable within 5s, otherwise Bing).
func (w *WindowRunner) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	req = normalizeSearchRequest(req)
	if req.Query == "" {
		return SearchResponse{}, errors.New("query is required")
	}
	if err := w.opts.DesktopCheck(w.opts.Environment); err != nil {
		return SearchResponse{}, err
	}
	executable := discoverBrowserExecutable(w.opts.Environment)
	if executable == "" {
		return SearchResponse{}, ErrBrowserUnavailable
	}
	searchCtx, cancel := context.WithTimeout(ctx, w.opts.OpenTimeout)
	defer cancel()

	release, err := w.acquire(searchCtx)
	if err != nil {
		return SearchResponse{}, err
	}
	defer release()

	engine := "google"
	targetURL := w.opts.GoogleSearchURL(req)
	probeCtx, probeCancel := context.WithTimeout(searchCtx, w.opts.GoogleProbeTimeout)
	_, probeErr := PreflightPublicRedirects(probeCtx, targetURL, 2)
	probeCancel()
	if probeErr != nil {
		if errors.Is(probeErr, ErrIntranetAddress) {
			return SearchResponse{}, probeErr
		}
		engine = "bing"
		targetURL = w.opts.BingSearchURL(req)
	}

	resp, err := w.searchOnEngine(searchCtx, executable, engine, targetURL, req)
	if err != nil && engine == "google" {
		// If Google failed in window, try Bing with remaining budget.
		bingURL := w.opts.BingSearchURL(req)
		if bingResp, bingErr := w.searchOnEngine(searchCtx, executable, "bing", bingURL, req); bingErr == nil {
			return bingResp, nil
		}
	}
	return resp, err
}

func (w *WindowRunner) searchOnEngine(ctx context.Context, executable, engine, targetURL string, req SearchRequest) (SearchResponse, error) {
	validated, err := ValidatePublicURL(ctx, targetURL)
	if err != nil {
		return SearchResponse{}, err
	}
	profileDir, err := createAnonymousProfileDir(executable, w.opts.Environment, "linger-web-win")
	if err != nil {
		return SearchResponse{}, fmt.Errorf("create anonymous window profile: %w", err)
	}
	defer func() { _ = os.RemoveAll(profileDir) }()

	snap, err := w.opts.ReadWindow(ctx, executable, profileDir, validated.String(), w.opts.Environment, true)
	if err != nil {
		return SearchResponse{}, err
	}
	finalURL := strings.TrimSpace(snap.URL)
	if finalURL == "" {
		finalURL = validated.String()
	}
	obs := PageObservation{
		URL:              finalURL,
		Title:            snap.Title,
		Text:             snap.Text,
		HasPasswordInput: snap.HasPasswordInput,
		IframeURLs:       snap.IframeURLs,
	}
	signal := ClassifySERP(obs)
	results := extractSERPResults(engine, snap.Links, req.Limit)
	return SearchResponse{
		Channel:  ChannelAnonymousWindow,
		Engine:   engine,
		Query:    req.Query,
		FinalURL: finalURL,
		Signal:   signal,
		Results:  results,
	}, nil
}
