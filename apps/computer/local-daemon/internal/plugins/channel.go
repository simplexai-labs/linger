package plugins

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// ChannelSpec declares a bundled private-chat transport. Only local manifests can name programs.
type ChannelSpec struct {
	ID           string   `json:"id" yaml:"id"`
	Capabilities []string `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	MaxTextChars *uint64  `json:"max_text_chars,omitempty" yaml:"max_text_chars,omitempty"`
	Name         string   `json:"name" yaml:"name"`
	Transport    string   `json:"transport" yaml:"transport"`
	Command      string   `json:"command" yaml:"command"`
	Args         []string `json:"args,omitempty" yaml:"args,omitempty"`
}

func validateChannels(entries []ChannelSpec) error {
	seen := map[string]bool{}
	for _, c := range entries {
		if len(entries) > 8 || !pluginIDPattern.MatchString(c.ID) || seen[c.ID] || c.Transport != "stdio" || strings.TrimSpace(c.Name) == "" || len(c.Name) > 120 || !dataFileName.MatchString(c.Command) || len(c.Args) > 16 {
			return errors.New("invalid or duplicate channel; use a bundled stdio command")
		}
		if c.MaxTextChars != nil && (*c.MaxTextChars < 128 || *c.MaxTextChars > 4096) {
			return errors.New("invalid channel text limit")
		}
		if c.Capabilities != nil && !slices.Contains(c.Capabilities, "text") {
			return errors.New("channel must support text")
		}
		for i, v := range c.Capabilities {
			if !slices.Contains([]string{"text", "image", "file", "typing"}, v) || slices.Contains(c.Capabilities[:i], v) {
				return errors.New("invalid channel capability")
			}
		}
		seen[c.ID] = true
		for _, arg := range c.Args {
			if strings.ContainsRune(arg, 0) || len(arg) > 512 {
				return errors.New("invalid channel argument")
			}
		}
	}
	return nil
}

type channelKey struct {
	connectorKey
	session string
}

type channelProcess struct {
	provisional bool
	inFlight    int
	draining    bool
	fingerprint string
	rpc         *stdioRPCSession
	grant       uint64
	timer       *time.Timer
}

func (m *Manager) pruneChannels(next map[string]resolvedPlugin) {
	m.channelMu.Lock()
	defer m.channelMu.Unlock()
	for k, p := range m.channels {
		if item, ok := next[k.plugin]; !ok || item.localGrant != p.grant || !item.diagnostic.Enabled {
			m.stopChannel(k, p)
		}
	}
}

func (m *Manager) hasChannelProcess(pluginID string) bool {
	m.channelMu.Lock()
	defer m.channelMu.Unlock()
	for k := range m.channels {
		if k.plugin == pluginID {
			return true
		}
	}
	return false
}

func (m *Manager) stopChannel(k channelKey, p *channelProcess) {
	if p != nil && m.channels[k] == p {
		p.timer.Stop()
		p.draining = true
		if p.rpc.close() != nil {
			// A late exit must also retire provisional credentials without another request.
			p.timer.Reset(45 * time.Second)
			return
		}
		delete(m.channels, k)
		if p.provisional {
			// A pairing can write credentials before its final owner prompt.
			// Supersession and expiry must discard that partial session.
			_ = m.removeChannelHome(k.connectorKey, p.fingerprint, k.session)
		}
	}
}

func (c ChannelSpec) permits(r wire.PluginChannelRequest) bool {
	if r.Method != "pair" && r.VerifyCode != "" || r.Method != "send_media" && r.DataBase64 != "" || r.DataSHA256 != "" {
		return false
	}
	if r.Method == "pair" {
		return len(r.VerifyCode) <= 512
	}
	if r.Method == "stop" || r.Method == "disconnect" {
		return true
	}
	if strings.TrimSpace(r.Peer) == "" {
		return false
	}
	switch r.Method {
	case "receive", "send":
		return true
	case "typing":
		return r.Active != nil && slices.Contains(c.Capabilities, "typing")
	case "send_media":
		kind := "file"
		if strings.HasPrefix(r.MediaType, "image/") {
			kind = "image"
		}
		return len(r.DataBase64) > 0 && len(r.DataBase64) <= base64.StdEncoding.EncodedLen(MaxSentMediaBytes) && slices.Contains(c.Capabilities, kind)
	}
	return false
}

// Pairability describes the local capability, not the remote account.
func (p resolvedPlugin) channelStatus(c ChannelSpec) string {
	d := p.diagnostic
	if !d.Enabled {
		return "disabled"
	}
	if d.AllowUnverified == nil || !*d.AllowUnverified {
		return "blocked"
	}
	if _, exe, _ := p.spec.bundledExecutable(c.Command); exe == "" {
		return "not_installed"
	}
	for _, field := range p.spec.AllowedEnv {
		if field.Required && p.env[field.Key] == "" {
			return "authentication_required"
		}
	}
	return "pairable"
}

func (k channelKey) sessionDir(fingerprint string) string {
	return filepath.Join("channel-sessions", k.plugin, fingerprint, k.connector, k.session)
}

// loginMarketplaceFile names the marketplace of the package that owns a login.
const loginMarketplaceFile = ".marketplace"

// ownsLogin reports whether a package can use a login paired under fingerprint.
// Besides the version that paired it, that is an update: an unmodified package
// from the same marketplace. Desktop installs only a newer release over an
// existing package, and the owner approves each version before it runs.
func (m *Manager) ownsLogin(spec Spec, key channelKey, fingerprint string) bool {
	if spec.fingerprint == fingerprint {
		return true
	}
	if spec.marketplace == "" || !key.valid(fingerprint) {
		return false
	}
	paired, err := privatefs.ReadFile(filepath.Join(m.stateDir, key.sessionDir(fingerprint), loginMarketplaceFile), maxReceiptBytes)
	return err == nil && string(paired) == spec.marketplace
}

// valid reports whether the names from a request are safe in a path.
func (k channelKey) valid(fingerprint string) bool {
	_, err := hex.DecodeString(fingerprint)
	return err == nil && len(fingerprint) == 64 && pluginIDPattern.MatchString(k.plugin) && pluginIDPattern.MatchString(k.connector) && dataFileName.MatchString(k.session)
}

func (m *Manager) removeChannelHome(k connectorKey, fingerprint, session string) error {
	root, err := os.OpenRoot(m.stateDir)
	if err == nil {
		defer root.Close()
		err = root.RemoveAll(channelKey{k, session}.sessionDir(fingerprint))
	}
	return err
}

// signOut lets the plugin end a login at its provider before Linger deletes it.
// It runs only a package that could still use the login, and its result never
// matters: the deletion must work without the provider or the plugin.
func (m *Manager) signOut(ctx context.Context, k connectorKey, fingerprint string, r wire.PluginChannelRequest) {
	_, p, err := m.channelProcess(k, fingerprint, r)
	if err != nil {
		return
	}
	p.signOut(ctx, k, r.Session)
	m.channelMu.Lock()
	p.inFlight--
	m.channelMu.Unlock()
}

func (p *channelProcess) signOut(ctx context.Context, k connectorKey, session string) {
	ctx, cancel := context.WithTimeout(ctx, channelCallLimit)
	defer cancel()
	if _, err := p.rpc.call(ctx, "channel/disconnect", wire.PluginChannelRequest{ChannelID: k.connector, Session: session, Method: "disconnect"}); err != nil {
		slog.Info("local_plugin.channel_sign_out_unconfirmed", "plugin_id", k.plugin, "channel_id", k.connector)
	}
}

// signOutAll ends every login of a plugin before an uninstall deletes them.
func (m *Manager) signOutAll(ctx context.Context, pluginID string) {
	sessions, _ := fs.Glob(os.DirFS(filepath.Join(m.stateDir, "channel-sessions", pluginID)), "*/*/*")
	var wg sync.WaitGroup
	for _, session := range sessions {
		// The same order as in sessionDir.
		names := strings.Split(session, "/")
		r := wire.PluginChannelRequest{ChannelID: names[1], Session: names[2], Method: "disconnect"}
		wg.Go(func() { m.signOut(ctx, connectorKey{pluginID, r.ChannelID}, names[0], r) })
	}
	wg.Wait()
}

// Forgetting a retired grant must work even after the package has been
// replaced, disabled or removed, so this never launches any code.
func (m *Manager) disconnectSession(k connectorKey, fingerprint, session string) (wire.PluginDiagnostic, *wire.PluginChannelResult, error) {
	d := wire.PluginDiagnostic{ID: k.plugin, Name: k.plugin, Source: "local", Fingerprint: fingerprint, Status: "not_installed", AllowedEnv: []wire.PluginEnvKeySpec{}, ConfiguredEnvKeys: []string{}, Models: []wire.RuntimeModel{}}
	key := channelKey{k, session}
	if !key.valid(fingerprint) || m.stateDir == "" {
		return d, nil, &PluginError{Code: CodeInvalidConfig, Message: "Invalid channel session."}
	}
	m.channelMu.Lock()
	defer m.channelMu.Unlock()
	if p := m.channels[key]; p != nil && p.fingerprint == fingerprint {
		m.stopChannel(key, p)
		if m.channels[key] != nil {
			return d, nil, &PluginError{Code: CodeProbeFailed, Message: "Channel shutdown was not confirmed.", Retryable: true}
		}
	}
	err := m.removeChannelHome(k, fingerprint, session)
	if err != nil && !os.IsNotExist(err) {
		return d, nil, &PluginError{Code: CodeProbeFailed, Message: "Could not remove channel credentials.", Retryable: true}
	}
	return d, &wire.PluginChannelResult{State: "stopped"}, nil
}

func (m *Manager) channelProcess(k connectorKey, fingerprint string, r wire.PluginChannelRequest) (wire.PluginDiagnostic, *channelProcess, error) {
	m.channelMu.Lock()
	defer m.channelMu.Unlock()
	m.cacheMu.Lock()
	item, ok := m.active[k.plugin]
	m.cacheMu.Unlock()
	d := item.publicDiagnostic()
	denied := &PluginError{Code: CodeInvalidConfig, Message: "Channel unavailable. Check the plugin, local execution policy and required fields."}
	key := channelKey{k, r.Session}
	if !ok || item.localGrant == 0 || fingerprint == "" || !dataFileName.MatchString(r.Session) || !m.ownsLogin(item.spec, key, fingerprint) {
		return d, nil, denied
	}
	// The caller matches the answer to the version it asked for.
	d.Fingerprint = fingerprint
	i := slices.IndexFunc(item.spec.Channels, func(c ChannelSpec) bool { return c.ID == k.connector })
	if i < 0 || !item.spec.Channels[i].permits(r) {
		return d, nil, denied
	}
	if r.Method != "stop" && (i >= len(d.Channels) || d.Channels[i].Status != "pairable") {
		return d, nil, denied
	}
	p := m.channels[key]
	if r.Method == "stop" {
		if p != nil {
			m.stopChannel(key, p)
			if m.channels[key] != nil {
				return d, nil, &PluginError{Code: CodeProbeFailed, Message: "Channel shutdown was not confirmed.", Retryable: true}
			}
		}
		return d, nil, nil
	}
	// A pairing poll cannot reopen an account, and traffic cannot use a pending login.
	if p != nil && r.Method != "disconnect" && (r.Method == "pair") != p.provisional {
		return d, nil, denied
	}
	if p != nil && p.draining && p.inFlight > 0 {
		return d, nil, denied
	}
	if p != nil && (p.draining || p.grant != item.localGrant) {
		m.stopChannel(key, p)
		if m.channels[key] != nil {
			return d, nil, denied
		}
		p = nil
	}
	if p == nil {
		c := item.spec.Channels[i]
		m.channelMu.Unlock()
		verified := m.canLaunch(k.plugin, item.localGrant)
		m.channelMu.Lock()
		if !verified || !m.grantActive(k.plugin, item.localGrant) {
			return d, nil, denied
		}
		if other := m.channels[key]; other != nil {
			if other.draining || other.provisional || other.grant != item.localGrant || r.Method == "pair" {
				return d, nil, denied
			}
			other.inFlight++
			other.timer.Reset(45 * time.Second)
			return d, other, nil
		}
		_, exe, _ := item.spec.bundledExecutable(c.Command)
		if exe == "" {
			return d, nil, denied
		}
		env := m.runtimeEnvironment(m.baseEnvironment())
		maps.Copy(env, item.env)
		path := filepath.Join(m.stateDir, key.sessionDir(fingerprint))
		home := filepath.Join(path, "home")
		// Only pairing creates a session. Reinstalling the same ZIP cannot silently
		// reactivate a binding left behind on the server.
		if r.Method != "pair" {
			for _, dir := range []string{path, home, filepath.Join(path, ".paired")} {
				if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
					return d, nil, denied
				}
			}
		} else {
			// A pending home alone cannot resume delivery after a crash.
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return d, nil, denied
			}
			if err := os.Mkdir(path, 0700); err != nil {
				return d, nil, denied
			}
			if err := os.Mkdir(home, 0700); err != nil {
				_ = m.removeChannelHome(k, fingerprint, r.Session)
				return d, nil, denied
			}
		}
		if item.spec.fingerprint == fingerprint && item.spec.marketplace != "" {
			// Without this file, an update only has to pair again.
			_ = privatefs.WriteFile(filepath.Join(path, loginMarketplaceFile), []byte(item.spec.marketplace), false)
		}
		env["LINGER_CHANNEL_HOME"] = home
		rpc, err := startStdioRPC(context.Background(), exe, c.Args, env)
		if err != nil {
			if r.Method == "pair" {
				_ = m.removeChannelHome(k, fingerprint, r.Session)
			}
			return d, nil, denied
		}
		p = &channelProcess{provisional: r.Method == "pair", fingerprint: fingerprint, rpc: rpc, grant: item.localGrant}
		if m.channels == nil {
			m.channels = map[channelKey]*channelProcess{}
		}
		m.channels[key] = p
	}
	// A disconnected supervisor cannot leave a listener running indefinitely.
	if p.timer != nil {
		p.timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(45*time.Second, func() {
		m.channelMu.Lock()
		defer m.channelMu.Unlock()
		if p.timer != timer {
			return
		}
		if p.inFlight > 0 {
			// Every call has its own limit, and an upload can take longer than this.
			timer.Reset(45 * time.Second)
			return
		}
		if p.provisional && !p.draining {
			// The provider may have linked the account before the owner gave up.
			// Draining keeps the pairing from completing in the meantime.
			p.draining = true
			p.inFlight++
			m.channelMu.Unlock()
			p.signOut(context.Background(), k, r.Session)
			m.channelMu.Lock()
			p.inFlight--
		}
		m.stopChannel(key, p)
	})
	p.timer = timer
	p.inFlight++
	return d, p, nil
}

// The daemon bounds the wire payload. Channels validates the interaction before forwarding it.
func validChallenge(method string, c *wire.PluginChannelChallenge) bool {
	if c == nil {
		return true
	}
	if method != "pair" || len(c.Value) > 3072 {
		return false
	}
	if c.Type != "view" {
		return len(c.Components) == 0 && slices.Contains([]string{"code", "qr", "url"}, c.Type)
	}
	if c.Value != "" || len(c.Components) == 0 || len(c.Components) > 8 {
		return false
	}
	for _, part := range c.Components {
		switch part.Type {
		case "qr", "link", "notice", "input", "confirm", "select":
		default:
			return false
		}
		if part.Tone != "" && part.Tone != "info" && part.Tone != "error" || utf8.RuneCountInString(part.Label) > 256 || utf8.RuneCountInString(part.Value) > 3072 || !validTranslations(part.Translations, 256) || len(part.Options) > 32 {
			return false
		}
		for _, option := range part.Options {
			if option.Value == "" || option.Label == "" || utf8.RuneCountInString(option.Value) > 128 || utf8.RuneCountInString(option.Label) > 128 || !validTranslations(option.Translations, 128) {
				return false
			}
		}
	}
	return true
}

func validTranslations(raw json.RawMessage, limit int) bool {
	if len(raw) == 0 {
		return true
	}
	var texts map[string]*string
	if json.Unmarshal(raw, &texts) != nil || texts == nil || len(texts) > 16 {
		return false
	}
	for _, s := range texts {
		if s == nil || utf8.RuneCountInString(*s) > limit {
			return false
		}
	}
	return true
}

func awaitsPairingInput(c *wire.PluginChannelChallenge) bool {
	return c != nil && (c.Type == "code" || slices.ContainsFunc(c.Components, func(part wire.PluginPairingComponent) bool {
		return part.Type == "input" || part.Type == "confirm" || part.Type == "select"
	}))
}

// MaxSentMediaBytes is the largest file a channel can send, which is also the
// largest one TeamHub stores.
const MaxSentMediaBytes = 50 * 1024 * 1024

const (
	maxChannelPeerBytes       = 192
	maxChannelExternalIDBytes = 256
	// maxChannelTextChars is the gateway contract's limit in code points.
	maxChannelTextChars = 16384
	channelTextCutMark  = "\n[truncated]"
	// maxChannelMediaBase64 is one received attachment of 1 MiB, encoded.
	maxChannelMediaBase64 = 1398104
	channelMediaCutMark   = "[attachment too large]"
	// TeamHub refuses an upload whose name or media type exceeds these.
	maxChannelFilenameBytes  = 255
	maxChannelMediaTypeBytes = 128
)

// boundInbound makes a received message deliverable and names what it changed.
// Failing the receive instead would leave the cursor behind the message, so
// the channel would fetch it again forever and never reach the next one.
func boundInbound(r *wire.PluginChannelResult) string {
	if len(r.Peer) > maxChannelPeerBytes || len(r.ExternalID) > maxChannelExternalIDBytes {
		// Neither its sender nor its identity can be checked. Only move past it.
		*r = wire.PluginChannelResult{State: "idle", Cursor: r.Cursor}
		return "message_skipped"
	}
	change := ""
	if len(r.DataBase64) > maxChannelMediaBase64 {
		r.Filename, r.MediaType, r.DataBase64 = "", "", ""
		r.Text = strings.TrimSpace(r.Text + "\n" + channelMediaCutMark)
		change = "media_dropped"
	}
	r.Filename = strings.ReplaceAll(r.Filename, "\x00", "")
	if cut := len(r.Filename) - maxChannelFilenameBytes; cut > 0 {
		// Keep the end, which names the file type.
		r.Filename = strings.ToValidUTF8(r.Filename[cut:], "")
	}
	if len(r.MediaType) > maxChannelMediaTypeBytes {
		r.MediaType = ""
	}
	// PostgreSQL text cannot hold U+0000.
	if strings.ContainsRune(r.Text, 0) {
		r.Text = strings.ReplaceAll(r.Text, "\x00", "")
		change = "text_sanitized"
	}
	if utf8.RuneCountInString(r.Text) <= maxChannelTextChars {
		return change
	}
	r.Text = string([]rune(r.Text)[:maxChannelTextChars-utf8.RuneCountInString(channelTextCutMark)]) + channelTextCutMark
	return "text_truncated"
}

// channelCall is what the plugin reads. A plugin that is not told to attach
// media describes it in the text instead.
type channelCall struct {
	wire.PluginChannelRequest
	AcceptsMedia bool `json:"accepts_media,omitempty"`
}

// channelCallLimit bounds one answer. Channels waits 20 seconds for it.
const channelCallLimit = 18 * time.Second

// ExchangeChannel dispatches one owner-scoped RPC without exposing secrets or
// Agent tools. acceptsMedia says whether the caller can take a received
// attachment and the account of a pairing.
func (m *Manager) ExchangeChannel(ctx context.Context, id, fingerprint string, r wire.PluginChannelRequest, acceptsMedia bool) (wire.PluginDiagnostic, *wire.PluginChannelResult, error) {
	k := connectorKey{id, r.ChannelID}
	key := channelKey{k, r.Session}
	if r.Method == "disconnect" {
		m.signOut(ctx, k, fingerprint, r)
		return m.disconnectSession(k, fingerprint, r.Session)
	}
	d, p, err := m.channelProcess(k, fingerprint, r)
	if err != nil {
		return d, nil, err
	}
	if p == nil {
		return d, &wire.PluginChannelResult{State: "stopped"}, nil
	}
	limit := channelCallLimit
	if r.Method == "send_media" {
		// The plugin uploads the whole file before it answers.
		limit = 170 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// A cancelled receive must not interrupt a send sharing its process.
	// Drain the transport after the last in-flight call, even if a write stalls.
	finished := false
	stop := context.AfterFunc(ctx, func() {
		m.channelMu.Lock()
		defer m.channelMu.Unlock()
		if finished || m.channels[key] != p {
			return
		}
		p.draining = true
		if p.inFlight == 1 {
			p.rpc.stop()
		}
	})
	defer func() {
		stop()
		m.channelMu.Lock()
		defer m.channelMu.Unlock()
		finished = true
		p.inFlight--
		if p.draining && p.inFlight == 0 {
			m.stopChannel(key, p)
		}
	}()
	raw, err := p.rpc.call(ctx, "channel/"+r.Method, channelCall{r, acceptsMedia && r.Method == "receive"})
	var result wire.PluginChannelResult
	if err == nil {
		err = json.Unmarshal(raw, &result)
	}
	if !acceptsMedia || r.Method != "receive" || result.State != "message" {
		result.Filename, result.MediaType, result.DataBase64 = "", "", ""
	}
	if !acceptsMedia || r.Method != "pair" || result.State != "paired" {
		result.Account = ""
	}
	if err == nil && r.Method == "receive" && result.State == "message" {
		if change := boundInbound(&result); change != "" {
			slog.Warn("local_plugin.channel_message_bounded", "plugin_id", id, "channel_id", r.ChannelID, "change", change)
		}
	}
	if err != nil || (r.Method == "pair" && len(raw) > 32768) || !validChallenge(r.Method, result.Challenge) || len(result.Qr) > 3072 || len(result.Cursor) > 512 || len(result.Peer) > maxChannelPeerBytes || len(result.Account) > maxChannelPeerBytes || len(result.ExternalID) > maxChannelExternalIDBytes || utf8.RuneCountInString(result.Text) > maxChannelTextChars || !slices.Contains([]string{"waiting", "paired", "idle", "message", "sent", "rejected", "unknown", "failed"}, result.State) {
		m.channelMu.Lock()
		if ctx.Err() != nil {
			p.draining = true
		} else {
			m.stopChannel(key, p)
		}
		m.channelMu.Unlock()
		return d, nil, &PluginError{Code: CodeProbeFailed, Message: "Channel did not return a valid result."}
	}
	m.channelMu.Lock()
	active := m.channels[key] == p
	if active && r.Method == "pair" && result.State == "paired" && strings.TrimSpace(result.Peer) != "" {
		if err := os.Mkdir(filepath.Join(m.stateDir, key.sessionDir(fingerprint), ".paired"), 0700); err != nil {
			m.stopChannel(key, p)
			m.channelMu.Unlock()
			return d, nil, &PluginError{Code: CodeProbeFailed, Message: "Could not persist channel pairing."}
		}
		p.provisional = false
	}
	// Owner review pauses polling. Keep the plugin alive for the pairing window.
	if active && result.State == "waiting" && awaitsPairingInput(result.Challenge) {
		p.timer.Reset(10 * time.Minute)
	}
	m.channelMu.Unlock()
	if !active {
		return d, nil, &PluginError{Code: CodeInvalidConfig, Message: "Channel revoked."}
	}
	return d, &result, nil
}
