package webaccess

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/clicredential"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"golang.org/x/net/publicsuffix"
)

const (
	// ChannelLoggedInWindow is CH4: persistent zero-CDP Agent browser window
	// carrying the user's sign-ins. It NEVER uses CDP flags.
	ChannelLoggedInWindow = "logged_in_window"

	defaultLoginWindowTimeout = 35 * time.Second
	defaultAuthVerifyTimeout  = 10 * time.Second
)

// ErrSiteNotAuthorized indicates TeamHub reported no active signed-in browsing
// grant for this (Human, Agent, site_domain), or the caller's Agent credential
// did not match the Daemon's trusted credential store.
var ErrSiteNotAuthorized = errors.New("site is not authorized for signed-in local browsing")

// LoginOpenRequest is the payload for POST /v1/web/login-open.
type LoginOpenRequest struct {
	URL        string `json:"url"`
	TenantID   string `json:"tenant_id"`
	AgentID    string `json:"agent_id"`
	AgentToken string `json:"agent_token"`
	RunID      string `json:"run_id,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
}

// LoginOpenResponse is returned by POST /v1/web/login-open.
type LoginOpenResponse struct {
	Channel        string `json:"channel"`
	SiteDomain     string `json:"site_domain"`
	URL            string `json:"url"`
	FinalURL       string `json:"final_url"`
	Title          string `json:"title,omitempty"`
	Text           string `json:"text"`
	Truncated      bool   `json:"truncated"`
	Signal         string `json:"signal"`
	TaskPagesUsed  int    `json:"task_pages_used"`
	DailyPagesUsed int    `json:"daily_pages_used"`
	MaxPagesTask   int    `json:"max_pages_per_task"`
	MaxPagesDay    int    `json:"max_pages_per_day"`
}

// SiteAuthorizer verifies at L5 directly against TeamHub that (tenantID,
// agentID) holds an active signed-in browsing grant for targetURL.
type SiteAuthorizer interface {
	Verify(ctx context.Context, tenantID, agentID, agentToken, targetURL string) (siteDomain string, authorized bool, err error)
}

// TeamHubSiteAuthorizer verifies CH4 site grants directly with TeamHub using
// ONLY the trusted TeamHub URL and Agent credential stored by the Daemon in
// clicredential.Store. Caller-supplied TeamHub URLs are never accepted.
type TeamHubSiteAuthorizer struct {
	store  *clicredential.Store
	client *http.Client
}

// NewTeamHubSiteAuthorizer constructs an L5 authorizer backed by the Daemon's
// private Agent CLI credential store.
func NewTeamHubSiteAuthorizer(store *clicredential.Store, client *http.Client) *TeamHubSiteAuthorizer {
	if client == nil {
		client = &http.Client{Timeout: defaultAuthVerifyTimeout}
	}
	return &TeamHubSiteAuthorizer{store: store, client: client}
}

// Verify checks the caller's Agent token against the Daemon's stored credential
// for (tenantID, agentID) and queries TeamHub with request_if_missing=false.
func (a *TeamHubSiteAuthorizer) Verify(ctx context.Context, tenantID, agentID, agentToken, targetURL string) (string, bool, error) {
	if a == nil || a.store == nil {
		return "", false, fmt.Errorf("%w: credential store unavailable", ErrSiteNotAuthorized)
	}
	tenantID = strings.TrimSpace(tenantID)
	agentID = strings.TrimSpace(agentID)
	agentToken = strings.TrimSpace(agentToken)
	if tenantID == "" || agentID == "" || agentToken == "" {
		return "", false, fmt.Errorf("%w: missing agent identity or credential", ErrSiteNotAuthorized)
	}
	inst, err := a.store.Lookup(tenantID, agentID)
	if err != nil {
		return "", false, fmt.Errorf("%w: agent credential not installed", ErrSiteNotAuthorized)
	}
	rawStored, err := privatefs.ReadFile(inst.CredentialPath, 8*1024)
	if err != nil {
		return "", false, fmt.Errorf("%w: could not read stored agent credential", ErrSiteNotAuthorized)
	}
	storedToken := strings.TrimSpace(string(rawStored))
	if storedToken == "" || subtle.ConstantTimeCompare([]byte(agentToken), []byte(storedToken)) != 1 {
		return "", false, fmt.Errorf("%w: agent credential mismatch", ErrSiteNotAuthorized)
	}
	endpoint := strings.TrimRight(inst.Profile.URL, "/") + "/api/agent/v1/web/site-authorizations/check"
	payload, err := json.Marshal(map[string]any{
		"url":                targetURL,
		"request_if_missing": false,
	})
	if err != nil {
		return "", false, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, defaultAuthVerifyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+storedToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("verify site authorization with TeamHub: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if err != nil {
		return "", false, fmt.Errorf("read TeamHub site authorization response: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", false, fmt.Errorf("%w: TeamHub refused agent authorization (%d)", ErrSiteNotAuthorized, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("TeamHub site authorization check failed with HTTP %d", resp.StatusCode)
	}
	var decoded struct {
		Authorized bool   `json:"authorized"`
		SiteDomain string `json:"site_domain"`
		TenantID   string `json:"tenant_id"`
		AgentID    string `json:"agent_id"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return "", false, fmt.Errorf("decode TeamHub site authorization response: %w", err)
	}
	if decoded.TenantID != "" && decoded.TenantID != tenantID {
		return "", false, fmt.Errorf("%w: tenant mismatch", ErrSiteNotAuthorized)
	}
	if decoded.AgentID != "" && decoded.AgentID != agentID {
		return "", false, fmt.Errorf("%w: agent mismatch", ErrSiteNotAuthorized)
	}
	if !decoded.Authorized || decoded.SiteDomain == "" {
		return decoded.SiteDomain, false, nil
	}
	return strings.ToLower(strings.TrimSpace(decoded.SiteDomain)), true, nil
}

// LoginWindowOptions configures LoginWindowRunner (CH4 logged-in zero-CDP window).
type LoginWindowOptions struct {
	StateDirectory string
	Environment    []string
	OpenTimeout    time.Duration
	Authorizer     SiteAuthorizer
	Budgets        *SiteBudgetTracker
	DesktopCheck   func(env []string) error
	ReadWindow     func(ctx context.Context, executable, profileDir, targetURL string, env []string) (windowSnapshot, error)
	PacePause      func() time.Duration
	Sleep          func(ctx context.Context, d time.Duration) error
}

// LoginWindowRunner executes CH4 page reads in the Computer's persistent
// zero-CDP Agent Chrome profile. It enforces:
//   - L5 authorization re-verification directly with TeamHub
//   - Public URL / non-intranet validation before & after redirects
//   - Centralized per-site task (20) and daily (100) budgets
//   - Serialized single-profile access with humanlike pacing
//   - Zero CDP flags (NEVER --remote-debugging-port or --remote-debugging-pipe)
//   - No fallback to CDP on unreadable/login/captcha pages
type LoginWindowRunner struct {
	opts     LoginWindowOptions
	sem      chan struct{}
	mu       sync.Mutex
	closed   bool
	lastRead time.Time
}

// NewLoginWindowRunner creates a CH4 logged-in zero-CDP window runner.
func NewLoginWindowRunner(opts LoginWindowOptions) *LoginWindowRunner {
	if opts.OpenTimeout <= 0 {
		opts.OpenTimeout = defaultLoginWindowTimeout
	}
	if len(opts.Environment) == 0 {
		opts.Environment = os.Environ()
	}
	if opts.Budgets == nil {
		opts.Budgets = NewSiteBudgetTracker(opts.StateDirectory, DefaultSiteBudgetConfig(), nil)
	}
	if opts.DesktopCheck == nil {
		opts.DesktopCheck = checkDesktopAvailable
	}
	if opts.ReadWindow == nil {
		opts.ReadWindow = openAndReadLoggedInWindow
	}
	if opts.PacePause == nil {
		opts.PacePause = func() time.Duration {
			return time.Duration(650+rand.IntN(1150)) * time.Millisecond //nolint:gosec // human pacing jitter, not a secret
		}
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepWithContext
	}
	return &LoginWindowRunner{
		opts: opts,
		sem:  make(chan struct{}, 1),
	}
}

// Close prevents new logged-in window reads from starting.
func (r *LoginWindowRunner) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	return nil
}

func (r *LoginWindowRunner) acquire(ctx context.Context) (func(), error) {
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		<-r.sem
		return nil, errors.New("logged-in window runner closed")
	}
	r.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { <-r.sem }) }, nil
}

// loggedInWindowBrowserArgs builds the persistent zero-CDP Chromium launch
// flags for CH4. It MUST NEVER include --remote-debugging-port,
// --remote-debugging-pipe, or --incognito.
func loggedInWindowBrowserArgs(profileDir, targetURL string) []string {
	args := []string{
		"--user-data-dir=" + profileDir,
		"--force-renderer-accessibility",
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

func persistentLoginProfileDir(stateDir, executable string, env []string) (string, error) {
	// On Linux Snap Chromium, confinement restricts writable directories outside
	// $HOME/snap/chromium/common, so keep the persistent profile there.
	if runtime.GOOS == "linux" && strings.Contains(executable, "/snap/") {
		home := envLookup(env, "HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			dir := filepath.Join(home, "snap", "chromium", "common", "linger-agent-chrome")
			if err := privatefs.EnsureDir(dir); err == nil {
				return dir, nil
			}
		}
	}
	base := strings.TrimSpace(stateDir)
	if base == "" {
		return "", errors.New("state directory is required for persistent logged-in browser profile")
	}
	dir := filepath.Join(base, "computer-tools", "agent-chrome")
	if err := privatefs.EnsureDir(dir); err != nil {
		return "", fmt.Errorf("prepare persistent agent browser profile: %w", err)
	}
	return dir, nil
}

func registrableDomainOfURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "" || net.ParseIP(host) != nil {
		return ""
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return strings.ToLower(domain)
}

// Open reads one public URL in the persistent zero-CDP Agent Chrome profile
// after L5 TeamHub authorization verification and per-site budget enforcement.
func (r *LoginWindowRunner) Open(ctx context.Context, req LoginOpenRequest) (LoginOpenResponse, error) {
	if r.opts.Authorizer == nil {
		return LoginOpenResponse{}, fmt.Errorf("%w: authorizer unavailable", ErrSiteNotAuthorized)
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL == "" {
		return LoginOpenResponse{}, fmt.Errorf("%w: url is required", ErrInvalidURL)
	}
	// Intranet guard runs BEFORE any TeamHub auth call or browser launch.
	validated, err := PreflightPublicRedirects(ctx, req.URL, defaultMaxRedirects)
	if err != nil {
		return LoginOpenResponse{}, err
	}
	initialDomain := registrableDomainOfURL(req.URL)
	finalPreflightDomain := registrableDomainOfURL(validated.String())
	if initialDomain == "" || finalPreflightDomain == "" {
		return LoginOpenResponse{}, fmt.Errorf("%w: URL must have a registrable public domain", ErrInvalidURL)
	}

	// L5: Verify authorization directly with TeamHub for the target domain.
	// If preflight redirected to another registrable domain, require
	// authorization for that destination domain as well (prevents open-redirect
	// authorization bypass).
	siteDomain, authorized, err := r.opts.Authorizer.Verify(ctx, req.TenantID, req.AgentID, req.AgentToken, validated.String())
	if err != nil {
		return LoginOpenResponse{}, err
	}
	if !authorized {
		return LoginOpenResponse{}, fmt.Errorf("%w: %s", ErrSiteNotAuthorized, finalPreflightDomain)
	}
	if siteDomain == "" {
		siteDomain = finalPreflightDomain
	}
	if initialDomain != finalPreflightDomain {
		_, initialAuthorized, initErr := r.opts.Authorizer.Verify(ctx, req.TenantID, req.AgentID, req.AgentToken, req.URL)
		if initErr != nil {
			return LoginOpenResponse{}, initErr
		}
		if !initialAuthorized {
			return LoginOpenResponse{}, fmt.Errorf("%w: %s", ErrSiteNotAuthorized, initialDomain)
		}
	}

	// Pre-flight budget check before acquiring desktop / launching Chrome.
	taskKey := strings.TrimSpace(req.TaskID)
	if taskKey == "" {
		taskKey = strings.TrimSpace(req.RunID)
	}
	if taskKey == "" {
		taskKey = "default"
	}
	taskUsed, dailyUsed, err := r.opts.Budgets.Check(req.AgentID, taskKey, siteDomain)
	if err != nil {
		return LoginOpenResponse{}, err
	}

	if err := r.opts.DesktopCheck(r.opts.Environment); err != nil {
		return LoginOpenResponse{}, err
	}
	executable := discoverBrowserExecutable(r.opts.Environment)
	if executable == "" {
		return LoginOpenResponse{}, ErrBrowserUnavailable
	}

	openCtx, cancel := context.WithTimeout(ctx, r.opts.OpenTimeout)
	defer cancel()

	release, err := r.acquire(openCtx)
	if err != nil {
		return LoginOpenResponse{}, err
	}
	defer release()

	// Apply calm human pacing between consecutive persistent-profile reads.
	r.mu.Lock()
	lastRead := r.lastRead
	r.mu.Unlock()
	if !lastRead.IsZero() {
		gap := r.opts.PacePause()
		if wait := time.Until(lastRead.Add(gap)); wait > 0 {
			if err := r.opts.Sleep(openCtx, wait); err != nil {
				return LoginOpenResponse{}, err
			}
		}
	}

	profileDir, err := persistentLoginProfileDir(r.opts.StateDirectory, executable, r.opts.Environment)
	if err != nil {
		return LoginOpenResponse{}, err
	}

	snap, err := r.opts.ReadWindow(openCtx, executable, profileDir, validated.String(), r.opts.Environment)
	r.mu.Lock()
	r.lastRead = time.Now()
	r.mu.Unlock()
	if err != nil {
		return LoginOpenResponse{}, err
	}

	finalURL := strings.TrimSpace(snap.URL)
	if finalURL == "" {
		finalURL = validated.String()
	} else {
		if _, checkErr := ValidatePublicURL(openCtx, finalURL); checkErr != nil {
			if errors.Is(checkErr, ErrIntranetAddress) || errors.Is(checkErr, ErrInvalidURL) {
				return LoginOpenResponse{}, checkErr
			}
		}
	}

	body, truncated := truncateBody(snap.Text)
	obs := PageObservation{
		URL:              finalURL,
		Title:            snap.Title,
		Text:             body,
		HasPasswordInput: snap.HasPasswordInput,
		IframeURLs:       snap.IframeURLs,
	}
	signal := ClassifyPage(obs)

	// If the browser redirected to a different non-SSO registrable domain that
	// was not authorized, never return its content as authorized; report
	// login_required if SSO or unauthorized otherwise.
	if finalDomain := registrableDomainOfURL(finalURL); finalDomain != "" && finalDomain != siteDomain && signal == SignalOK {
		_, destAuth, destErr := r.opts.Authorizer.Verify(openCtx, req.TenantID, req.AgentID, req.AgentToken, finalURL)
		if destErr != nil || !destAuth {
			return LoginOpenResponse{}, fmt.Errorf("%w: redirected to unauthorized site %s", ErrSiteNotAuthorized, finalDomain)
		}
	}

	cfg := r.opts.Budgets.Config()
	if signal == SignalOK {
		taskUsed, dailyUsed, err = r.opts.Budgets.Consume(req.AgentID, taskKey, siteDomain)
		if err != nil {
			return LoginOpenResponse{}, err
		}
	}

	return LoginOpenResponse{
		Channel:        ChannelLoggedInWindow,
		SiteDomain:     siteDomain,
		URL:            validated.String(),
		FinalURL:       finalURL,
		Title:          strings.TrimSpace(snap.Title),
		Text:           body,
		Truncated:      truncated,
		Signal:         signal,
		TaskPagesUsed:  taskUsed,
		DailyPagesUsed: dailyUsed,
		MaxPagesTask:   cfg.MaxPagesPerTask,
		MaxPagesDay:    cfg.MaxPagesPerDay,
	}, nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
