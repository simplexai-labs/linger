package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestChannelNeedsLiveGrantAndPairedSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test transport is a shell script")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "plugins", "example")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"manifest.json": `{"id":"example","name":"Example","channels":[{"id":"private","name":"Test chat","command":"test-channel","transport":"stdio"}]}`,
		"bin/test-channel": `#!/bin/sh
read -r line
case "$line" in
  *oversized*) printf '{"jsonrpc":"2.0","id":1,"result":{"state":"waiting","challenge":{"type":"view","components":[{"type":"notice","label":"%0257d"}]}}}\n' 0 ;;
  *concurrent*)
    printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"state":"paired","peer":"self"}}'
    read -r line
    read -r line
    sleep 0.25
    printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"state":"sent"}}'
    read -r line
    exit ;;
  *channel/receive*) printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"state":"idle"}}' ;;
  *replacement*) printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"state":"waiting","challenge":{"type":"code"}}}' ;;
  *) printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"state":"paired","peer":"self"}}' ;;
esac
read -r line
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"state":"idle"}}'
read -r line
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	m := NewManager(Options{StateDirectory: root, PluginsDirectory: filepath.Dir(dir), TempBase: root})
	fp := consent(t, m, "example")
	configure := func(input ConfigureInput) {
		t.Helper()
		if _, err := m.Configure(t.Context(), input); err != nil {
			t.Fatal(err)
		}
	}
	r := wire.PluginChannelRequest{ChannelID: "private", Session: "local-123", Method: "pair"}
	deny := func(fingerprint string) {
		t.Helper()
		if _, _, err := m.ExchangeChannel(t.Context(), "example", fingerprint, r, true); err == nil {
			t.Fatal("expected refusal")
		}
	}
	deny(fp)
	configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: boolPtrForTest(true)})
	configure(ConfigureInput{PluginID: "example", Fingerprint: fp, Enabled: boolPtrForTest(true)})
	defer m.pruneChannels(nil)
	deny(fp + "x")
	r.Session = "../stale"
	deny(fp)
	r.Session = "local-123"
	r.Method = "send"
	r.Peer = "self"
	deny(fp)
	r.Method = "pair"
	r.Session = "oversized"
	deny(fp)
	r.Session = "abandoned"
	pending := channelKey{connectorKey{"example", "private"}, r.Session}
	_, provisional, err := m.channelProcess(pending.connectorKey, fp, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Method = "receive"
	deny(fp)
	r.Method = "pair"
	r.Session = "local-123"
	_, reply, err := m.ExchangeChannel(t.Context(), "example", fp, r, true)
	if err != nil || reply == nil || reply.State != "paired" {
		t.Fatalf("pair: %v %v", reply, err)
	}
	deny(fp) // A duplicate start cannot overwrite a paired session.
	t.Run("cold start requires committed pairing", func(t *testing.T) {
		cold := NewManager(Options{StateDirectory: root, PluginsDirectory: filepath.Dir(dir), TempBase: root})
		defer cold.Close()
		cold.Discover(t.Context(), nil)
		req := r
		req.Method = "receive"
		req.Session = "abandoned"
		if _, _, err := cold.ExchangeChannel(t.Context(), "example", fp, req, true); err == nil {
			t.Fatal("accepted a provisional session after restart")
		}
		req.Session = r.Session
		if _, result, err := cold.ExchangeChannel(t.Context(), "example", fp, req, true); err != nil || result.State != "idle" {
			t.Fatal("lost paired session on restart", err)
		}
	})
	t.Run("cancelling a receive lets an in-flight send finish", func(t *testing.T) {
		req := r
		req.Session = "concurrent"
		if _, _, err := m.ExchangeChannel(t.Context(), "example", fp, req, true); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request := func(ctx context.Context, method string) <-chan error {
			r := req
			r.Method = method
			ch := make(chan error, 1)
			go func() { _, _, err := m.ExchangeChannel(ctx, "example", fp, r, true); ch <- err }()
			return ch
		}
		pending := func(count int) {
			t.Helper()
			key := channelKey{connectorKey{"example", "private"}, req.Session}
			for range 100 {
				m.channelMu.Lock()
				proc := m.channels[key]
				m.channelMu.Unlock()
				if proc == nil {
					t.Fatal("lost session")
				}
				proc.rpc.pendMu.Lock()
				n := len(proc.rpc.pending)
				proc.rpc.pendMu.Unlock()
				if n == count {
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("expected in-flight request")
		}
		recv := request(ctx, "receive")
		pending(1)
		send := request(t.Context(), "send")
		pending(2)
		// An upload can outlast the idle timer.
		m.channelMu.Lock()
		m.channels[channelKey{connectorKey{"example", "private"}, req.Session}].timer.Reset(0)
		m.channelMu.Unlock()
		cancel()
		if <-recv == nil {
			t.Fatal("cancelled receive succeeded")
		}
		if err := <-send; err != nil {
			t.Fatal("unrelated send failed", err)
		}
	})
	// Arrival order is not pairing order. Simulate expiry of just the abandoned attempt.
	m.channelMu.Lock()
	independent := m.channels[pending] == provisional
	m.stopChannel(pending, provisional)
	m.channelMu.Unlock()
	if !independent {
		t.Fatal("another start stopped an unrelated pairing")
	}
	if _, err := os.Stat(filepath.Join(root, "channel-sessions", "example", fp, "private", "abandoned")); !os.IsNotExist(err) {
		t.Fatal("abandoned setup left local credentials")
	}
	// A local success is not proof of a committed binding. TeamHub can
	// retire it after restart without disconnecting the retained account.
	r.Session = "unconfirmed"
	if _, result, err := m.ExchangeChannel(t.Context(), "example", fp, r, true); err != nil || result.State != "paired" {
		t.Fatal("pair", err)
	}
	m.pruneChannels(nil)
	cold := NewManager(Options{StateDirectory: root, PluginsDirectory: filepath.Dir(dir), TempBase: root})
	defer cold.Close()
	r.Method = "disconnect"
	if _, _, err := cold.ExchangeChannel(t.Context(), "example", fp, r, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "channel-sessions", "example", fp, "private", r.Session)); !os.IsNotExist(err) {
		t.Fatal("uncommitted session survived cleanup")
	}
	r.Session, r.Method = "local-123", "receive"
	diag, result, err := m.ExchangeChannel(t.Context(), "example", fp, r, true)
	if err != nil || result.State != "idle" {
		t.Fatal("cleanup lost current session", err)
	}
	if diag.AllowUnverified != nil {
		t.Fatal("channel reply reported the Computer-wide switch as the plugin's own permission")
	}
	r.Method = "pair"
	r.Session = "tampered"
	if err := os.WriteFile(filepath.Join(dir, "new-dependency"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	deny(fp)
	if err := os.Remove(filepath.Join(dir, "new-dependency")); err != nil {
		t.Fatal(err)
	}
	r.Session = "replacement"
	if _, result, err := m.ExchangeChannel(t.Context(), "example", fp, r, true); err != nil || result.State != "waiting" {
		t.Fatal("replacement did not start", err)
	}
	r.Session, r.Method = "local-123", "receive"
	if _, result, err := m.ExchangeChannel(t.Context(), "example", fp, r, true); err != nil || result.State != "idle" {
		t.Fatal("reconnect interrupted existing account", err)
	}
	configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: boolPtrForTest(false)})
	deny(fp)
	if m.inventory.Plugins[0].Channels[0].Status != "blocked" {
		t.Fatal("stale pairing permission after policy change")
	}
	if _, err := os.Stat(filepath.Join(root, "channel-sessions", "example", fp, "private", "replacement")); !os.IsNotExist(err) {
		t.Fatal("pending session survived policy revocation")
	}
	configure(ConfigureInput{PluginID: "example", Fingerprint: fp, Enabled: boolPtrForTest(false)})
	deny(fp)
	dir1 := filepath.Join(root, "channel-sessions", "example", fp, "private", r.Session)
	if _, err := os.Stat(dir1); err != nil {
		t.Fatal("pause forgot the login")
	}
	dir2 := filepath.Join(filepath.Dir(dir1), "newer")
	if err := os.Mkdir(dir2, 0700); err != nil {
		t.Fatal(err)
	}
	r.Method = "disconnect"
	for range 2 {
		if _, _, err := m.ExchangeChannel(t.Context(), "example", fp, r, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(dir1); !os.IsNotExist(err) {
		t.Fatal("disconnect kept the retired login")
	}
	if _, err := os.Stat(dir2); err != nil {
		t.Fatal("disconnect removed another login")
	}
	r.Session = ".."
	deny(fp)
	configure(ConfigureInput{PluginID: "example", Fingerprint: fp, Uninstall: true})
	if _, err := os.Stat(filepath.Join(root, "channel-sessions", "example")); !os.IsNotExist(err) {
		t.Fatal("channel credentials survived uninstall")
	}
}

func TestUninstallSignsOutFirst(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test transport is a shell script")
	}
	for name, stopped := range map[string]bool{"running": false, "stopped": true} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			calls := filepath.Join(root, "calls")
			dir := filepath.Join(root, "plugins", "example")
			writePublicationFile(t, filepath.Join(dir, "manifest.json"), `{"id":"example","name":"Example","channels":[{"id":"private","name":"Test chat","command":"test-channel","transport":"stdio"}]}`)
			script := `#!/bin/sh
id=0
while read -r line; do
  id=$((id + 1))
  state='"paired","peer":"self"'
  case "$line" in
    *channel/disconnect*) echo "$LINGER_CHANNEL_HOME" >>"` + calls + `"; state='"stopped"' ;;
  esac
  printf '{"jsonrpc":"2.0","id":%d,"result":{"state":%s}}\n' "$id" "$state"
done
`
			if err := os.MkdirAll(filepath.Join(dir, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "bin", "test-channel"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			m := NewManager(Options{StateDirectory: root, PluginsDirectory: filepath.Dir(dir), TempBase: root})
			defer m.Close()
			fp := consent(t, m, "example")
			for _, input := range []ConfigureInput{
				{PluginID: LocalPolicyPluginID, AllowUnverified: boolPtrForTest(true)},
				{PluginID: "example", Fingerprint: fp, Enabled: boolPtrForTest(true)},
			} {
				if _, err := m.Configure(t.Context(), input); err != nil {
					t.Fatal(err)
				}
			}
			want := []string{}
			for _, session := range []string{"local-1", "local-2"} {
				if _, result, err := m.ExchangeChannel(t.Context(), "example", fp, wire.PluginChannelRequest{ChannelID: "private", Session: session, Method: "pair"}, true); err != nil || result.State != "paired" {
					t.Fatal("pair", result, err)
				}
				want = append(want, filepath.Join(root, channelKey{connectorKey{"example", "private"}, session}.sessionDir(fp), "home"))
			}
			if stopped {
				m.pruneChannels(nil)
			}
			if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "example", Fingerprint: fp, Uninstall: true}); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(calls)
			got := strings.Fields(string(data))
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("signed out = %q, want %q", got, want)
			}
			if _, err := os.Stat(filepath.Join(root, "channel-sessions", "example")); !os.IsNotExist(err) {
				t.Fatal("uninstall kept the logins")
			}
		})
	}
}

func TestChannelLoginAcrossPackageVersions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test transport is a shell script")
	}
	const marketplace = "example/plugins"
	for name, tc := range map[string]struct {
		update func(t *testing.T, root string)
		keeps  bool
	}{
		"update from the same marketplace": {func(t *testing.T, root string) { writeReceipt(t, root, marketplace) }, true},
		"package from another marketplace": {func(t *testing.T, root string) { writeReceipt(t, root, "other/plugins") }, false},
		"edited package":                   {func(*testing.T, string) {}, false},
		"imported package":                 {func(t *testing.T, root string) { _ = os.Remove(filepath.Join(root, receiptFile)) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			calls, hold := filepath.Join(root, "calls"), filepath.Join(root, "hold")
			dir := filepath.Join(root, "plugins", "example")
			install := func(version string) {
				t.Helper()
				writePublicationFile(t, filepath.Join(dir, "manifest.json"), `{"id":"example","name":"Example","channels":[{"id":"private","name":"Test chat","command":"test-channel","transport":"stdio"}]}`)
				script := `#!/bin/sh
id=0
while read -r line; do
  id=$((id + 1))
  case "$line" in
    *channel/disconnect*) echo "$LINGER_CHANNEL_HOME signed out by ` + version + `" >>"` + calls + `"; while [ -e "` + hold + `" ]; do sleep 0.01; done; state='"stopped"' ;;
    *abandoned*) state='"waiting","challenge":{"type":"code"}' ;;
    *channel/pair*) state='"paired","peer":"self"' ;;
    *channel/receive*) state='"idle"' ;;
  esac
  printf '{"jsonrpc":"2.0","id":%d,"result":{"state":%s}}\n' "$id" "$state"
done
`
				if err := os.MkdirAll(filepath.Join(dir, "bin"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "bin", "test-channel"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			install("one")
			writeReceipt(t, dir, marketplace)
			m := NewManager(Options{StateDirectory: root, PluginsDirectory: filepath.Dir(dir), TempBase: root})
			defer m.Close()
			enable := func(fingerprint string) {
				t.Helper()
				if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "example", Fingerprint: fingerprint, Enabled: boolPtrForTest(true)}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: boolPtrForTest(true)}); err != nil {
				t.Fatal(err)
			}
			paired := consent(t, m, "example")
			enable(paired)
			exchange := func(method string) (wire.PluginDiagnostic, *wire.PluginChannelResult, error) {
				return m.ExchangeChannel(t.Context(), "example", paired, wire.PluginChannelRequest{ChannelID: "private", Session: "local-1", Method: method, Peer: "self"}, true)
			}
			if _, result, err := exchange("pair"); err != nil || result.State != "paired" {
				t.Fatal("pair", result, err)
			}
			m.pruneChannels(nil)

			// The account may be linked before the owner gives up on pairing.
			pending := channelKey{connectorKey{"example", "private"}, "abandoned"}
			if _, result, err := m.ExchangeChannel(t.Context(), "example", paired, wire.PluginChannelRequest{ChannelID: "private", Session: pending.session, Method: "pair"}, true); err != nil || result.State != "waiting" {
				t.Fatal("pending", result, err)
			}
			if err := os.WriteFile(hold, nil, 0600); err != nil {
				t.Fatal(err)
			}
			m.channelMu.Lock()
			m.channels[pending].timer.Reset(0)
			m.channelMu.Unlock()
			waitFor := func(path string, exists bool) {
				t.Helper()
				for range 500 {
					if _, err := os.Stat(path); os.IsNotExist(err) != exists {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatal("timed out waiting for", path)
			}
			waitFor(calls, true)
			// Completing it now would report a login that is about to be deleted.
			late, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			if _, _, err := m.ExchangeChannel(late, "example", paired, wire.PluginChannelRequest{ChannelID: "private", Session: pending.session, Method: "pair"}, true); err == nil || late.Err() != nil {
				t.Fatal("a pairing continued during its sign-out", err)
			}
			if err := os.Remove(hold); err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(root, pending.sessionDir(paired))
			waitFor(home, false)
			if got, _ := os.ReadFile(calls); string(got) != filepath.Join(home, "home")+" signed out by one\n" {
				t.Fatalf("abandoned pairing: sign-out = %q", got)
			}
			if err := os.Remove(calls); err != nil {
				t.Fatal(err)
			}

			install("two")
			tc.update(t, dir)
			current := consent(t, m, "example")
			if current == paired {
				t.Fatal("the package did not change")
			}
			m.Discover(t.Context(), nil)
			if _, _, err := exchange("receive"); err == nil {
				t.Fatal("a version that the owner has not approved used the login")
			}
			enable(current)
			diagnostic, result, err := exchange("receive")
			if kept := err == nil && result.State == "idle"; kept != tc.keeps {
				t.Fatalf("kept the login = %v: %v", kept, err)
			}
			if tc.keeps && diagnostic.Fingerprint != paired {
				t.Fatal("the answer does not match the request")
			}

			login := channelKey{connectorKey{"example", "private"}, "local-1"}.sessionDir(paired)
			if _, _, err := exchange("disconnect"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, login)); !os.IsNotExist(err) {
				t.Fatal("disconnect kept the login")
			}
			want := ""
			if tc.keeps {
				want = filepath.Join(root, login, "home") + " signed out by two\n"
			}
			if got, _ := os.ReadFile(calls); string(got) != want {
				t.Fatalf("sign-out = %q, want %q", got, want)
			}
		})
	}
}

// A channel's cursor moves only with a delivered result, so an unusual message
// must still produce one or every later message waits behind it.
func TestChannelReportsSanitizationWithoutTruncation(t *testing.T) {
	msg := wire.PluginChannelResult{Text: "a\x00b", Cursor: "next"}
	if change := boundInbound(&msg); change != "text_sanitized" || msg.Text != "ab" || msg.Cursor != "next" {
		t.Fatalf("change=%q message=%+v", change, msg)
	}
	if change := boundInbound(&msg); change != "" {
		t.Errorf("unchanged message reported %q", change)
	}
}

func TestChannelReceiveMovesPastUnusualMessages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test transport is a shell script")
	}
	mark := channelTextCutMark
	long := strings.Repeat("\u00e9", maxChannelTextChars)
	for name, c := range map[string]struct {
		older      bool
		sent, want wire.PluginChannelResult
	}{
		"longest text": {
			sent: wire.PluginChannelResult{Peer: "self", ExternalID: "one", Text: long},
			want: wire.PluginChannelResult{State: "message", Peer: "self", ExternalID: "one", Text: long, Cursor: "c1"},
		},
		"oversized text": {
			sent: wire.PluginChannelResult{Peer: "self", ExternalID: "one", Text: long + "\u00e9"},
			want: wire.PluginChannelResult{State: "message", Peer: "self", ExternalID: "one", Text: strings.Repeat("\u00e9", maxChannelTextChars-len(mark)) + mark, Cursor: "c1"},
		},
		"unstorable character": {
			sent: wire.PluginChannelResult{Peer: "self", ExternalID: "one", Text: "a\x00b"},
			want: wire.PluginChannelResult{State: "message", Peer: "self", ExternalID: "one", Text: "ab", Cursor: "c1"},
		},
		"attachment": {
			sent: wire.PluginChannelResult{Peer: "self", ExternalID: "one", Filename: "photo.jpg", MediaType: "image/jpeg", DataBase64: strings.Repeat("A", maxChannelMediaBase64)},
			want: wire.PluginChannelResult{State: "message", Peer: "self", ExternalID: "one", Filename: "photo.jpg", MediaType: "image/jpeg", DataBase64: strings.Repeat("A", maxChannelMediaBase64), Cursor: "c1"},
		},
		"oversized attachment": {
			sent: wire.PluginChannelResult{Peer: "self", ExternalID: "one", Text: "see this", Filename: "photo.jpg", MediaType: "image/jpeg", DataBase64: strings.Repeat("A", maxChannelMediaBase64+4)},
			want: wire.PluginChannelResult{State: "message", Peer: "self", ExternalID: "one", Text: "see this\n" + channelMediaCutMark, Cursor: "c1"},
		},
		"oversized attachment name": {
			sent: wire.PluginChannelResult{Peer: "self", ExternalID: "one", Filename: strings.Repeat("\u00e9", 200) + ".pdf", MediaType: strings.Repeat("m", 129), DataBase64: "AAAA"},
			want: wire.PluginChannelResult{State: "message", Peer: "self", ExternalID: "one", Filename: strings.Repeat("\u00e9", 125) + ".pdf", DataBase64: "AAAA", Cursor: "c1"},
		},
		"attachment for an older service": {
			older: true,
			sent:  wire.PluginChannelResult{Peer: "self", ExternalID: "one", Text: "see this", Filename: "photo.jpg", MediaType: "image/jpeg", DataBase64: "AAAA"},
			want:  wire.PluginChannelResult{State: "message", Peer: "self", ExternalID: "one", Text: "see this", Cursor: "c1"},
		},
		"oversized sender": {
			sent: wire.PluginChannelResult{Peer: strings.Repeat("p", maxChannelPeerBytes+1), ExternalID: "one", Text: "hi"},
			want: wire.PluginChannelResult{State: "idle", Cursor: "c1"},
		},
		"oversized id": {
			sent: wire.PluginChannelResult{Peer: "self", ExternalID: strings.Repeat("i", maxChannelExternalIDBytes+1), Text: "hi"},
			want: wire.PluginChannelResult{State: "idle", Cursor: "c1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "plugins", "example")
			if err := os.MkdirAll(filepath.Join(dir, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			c.sent.State, c.sent.Cursor = "message", "c1"
			first, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "result": c.sent})
			if err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{
				"manifest.json": `{"id":"example","name":"Example","channels":[{"id":"private","name":"Test chat","command":"test-channel","transport":"stdio"}]}`,
				"message.json":  string(first) + "\n",
				"bin/test-channel": `#!/bin/sh
read -r line
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"state":"paired","peer":"self","account":"other"}}'
read -r line
printf '%s' "$line" > "$LINGER_CHANNEL_HOME/asked"
cat "${0%/*}/../message.json"
read -r line
case "$line" in *'"cursor":"c1"'*) printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"state":"message","peer":"self","external_id":"two","text":"next","cursor":"c2"}}' ;; esac
read -r line
printf '%s\n' '{"jsonrpc":"2.0","id":4,"result":{"state":"message","account":"other","filename":"photo.jpg","media_type":"image/jpeg","data_base64":"AAAA"}}'
read -r line
`,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			m := NewManager(Options{StateDirectory: root, PluginsDirectory: filepath.Dir(dir), TempBase: root})
			defer m.pruneChannels(nil)
			fp := consent(t, m, "example")
			for _, input := range []ConfigureInput{
				{PluginID: LocalPolicyPluginID, AllowUnverified: boolPtrForTest(true)},
				{PluginID: "example", Fingerprint: fp, Enabled: boolPtrForTest(true)},
			} {
				if _, err := m.Configure(t.Context(), input); err != nil {
					t.Fatal(err)
				}
			}
			r := wire.PluginChannelRequest{ChannelID: "private", Session: "local-1", Method: "pair"}
			_, result, err := m.ExchangeChannel(t.Context(), "example", fp, r, !c.older)
			if err != nil || (result.Account == "other") == c.older {
				t.Fatalf("paired with %+v %v", result, err)
			}
			r.Method, r.Peer = "receive", "self"
			_, result, err = m.ExchangeChannel(t.Context(), "example", fp, r, !c.older)
			if err != nil {
				t.Fatal("the message blocks the channel", err)
			}
			asked, err := os.ReadFile(filepath.Join(m.stateDir, channelKey{connectorKey{"example", "private"}, "local-1"}.sessionDir(fp), "home", "asked"))
			if err != nil || strings.Contains(string(asked), `"accepts_media":true`) == c.older {
				t.Fatalf("the plugin was asked %s %v", asked, err)
			}
			if !reflect.DeepEqual(*result, c.want) {
				t.Fatalf("delivered state=%q id=%q cursor=%q text of %d bytes", result.State, result.ExternalID, result.Cursor, len(result.Text))
			}
			r.Cursor = result.Cursor
			if _, result, err = m.ExchangeChannel(t.Context(), "example", fp, r, true); err != nil || result.Text != "next" {
				t.Fatalf("the next message was not delivered: %+v %v", result, err)
			}
			// The service disconnects the Computer over a field it does not expect.
			r.Method = "send"
			if _, result, err = m.ExchangeChannel(t.Context(), "example", fp, r, true); err != nil || !reflect.DeepEqual(*result, wire.PluginChannelResult{State: "message"}) {
				t.Fatalf("a send returned %+v %v", result, err)
			}
		})
	}
}

func TestChannelPairingView(t *testing.T) {
	c := &wire.PluginChannelChallenge{Type: "view", Components: []wire.PluginPairingComponent{{Type: "qr", Value: "device"}, {Type: "notice", Label: "Scan"}}}
	if !validChallenge("pair", c) || validChallenge("receive", c) || awaitsPairingInput(c) {
		t.Fatal("a view must be scoped to pairing")
	}
	for _, action := range []string{"input", "select", "confirm"} {
		c.Components[1].Type = action
		if !awaitsPairingInput(c) {
			t.Fatal("paused owner review must keep the plugin alive")
		}
	}
	c.Components = make([]wire.PluginPairingComponent, 9)
	if validChallenge("pair", c) {
		t.Fatal("oversized view")
	}
	c.Components = nil
	if validChallenge("pair", c) {
		t.Fatal("empty view")
	}
	c.Type = "script"
	if validChallenge("pair", c) {
		t.Fatal("unknown challenge")
	}
	c.Type = "code"
	if !validChallenge("pair", c) || !awaitsPairingInput(c) {
		t.Fatal("legacy code prompt")
	}
}

func TestRejectAmbiguousChannelDeclarations(t *testing.T) {
	spec := ChannelSpec{ID: "private", Name: "Private", Transport: "stdio", Command: "chat"}
	if validateChannels([]ChannelSpec{spec, spec}) == nil {
		t.Fatal("accepted duplicate id")
	}
	spec.Command = "../chat"
	if validateChannels([]ChannelSpec{spec}) == nil {
		t.Fatal("accepted path traversal")
	}
}

func TestChannelCapabilitiesEnforceTheReviewedManifest(t *testing.T) {
	spec := ChannelSpec{ID: "chat", Name: "Inbox", Transport: "stdio", Command: "tool"}
	for _, bad := range [][]string{{"typing"}, {"text", "text"}, {"text", "unsupported"}} {
		spec.Capabilities = bad
		if validateChannels([]ChannelSpec{spec}) == nil {
			t.Fatalf("accepted invalid capabilities %v", bad)
		}
	}
	spec.Capabilities = []string{"text", "image"}
	active := true
	if spec.permits(wire.PluginChannelRequest{Method: "typing", Peer: "owner", Active: &active}) || spec.permits(wire.PluginChannelRequest{Method: "send", Peer: "owner", VerifyCode: "secret"}) {
		t.Fatal("accepted undeclared method or out of scope verification")
	}
	media := wire.PluginChannelRequest{Method: "send_media", Peer: "owner", DataBase64: "AQ==", MediaType: "image/png"}
	if !spec.permits(media) {
		t.Fatal("image rejected")
	}
	media.MediaType = "application/pdf"
	if spec.permits(media) {
		t.Fatal("file accepted without permission")
	}
}

func TestPairabilityIsSpecificToEachChannel(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sample")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "chat"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{StateDirectory: t.TempDir()})
	spec := Spec{ID: "sample", sourcePath: dir, Channels: []ChannelSpec{{ID: "missing", Command: "absent"}}}
	stored := storedPluginEntry{Enabled: boolPtrForTest(true)}
	eval := func(allow bool) wire.PluginDiagnostic {
		return m.evaluatePlugin(t.Context(), spec, stored, allow, nil, newProbeCache()).diagnostic
	}
	if d := eval(true); d.Installed || d.Status != "not_installed" {
		t.Fatalf("missing executable: %s", d.Status)
	}
	spec.Channels = append(spec.Channels, ChannelSpec{ID: "second", Command: "chat"})
	spec.Skills = []SkillSpec{{Name: "notes"}}
	spec.AllowedEnv = []EnvKeySpec{{Key: "CHAT_TOKEN", Required: true}}
	if d := eval(true); d.Status != "ready" || d.Channels[1].Status != "authentication_required" {
		t.Fatalf("mixed package: %+v", d.Channels)
	}
	stored.Env = map[string]string{"CHAT_TOKEN": "fixture"}
	if d := eval(true); d.Channels[0].Status != "not_installed" || d.Channels[1].Status != "pairable" {
		t.Fatal(d.Channels)
	}
	if d := eval(false); d.Channels[1].Status != "blocked" {
		t.Fatal(d.Channels)
	}
}

func TestLateChannelCleanupCanBeRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := channelKey{connectorKey: connectorKey{plugin: "example"}}
		rpc := &stdioRPCSession{reaped: make(chan struct{})}
		rpc.once.Do(func() {}) // The shutdown signal has already been sent.
		proc := &channelProcess{rpc: rpc, timer: time.NewTimer(time.Hour)}
		root := t.TempDir()
		m := NewManager(Options{StateDirectory: filepath.Join(root, "state"), PluginsDirectory: root})
		manifest := filepath.Join(root, "example.yml")
		if err := os.WriteFile(manifest, []byte("id: example\nname: Example\ncommand: example\n"), 0600); err != nil {
			t.Fatal(err)
		}
		remove := ConfigureInput{PluginID: "example", Fingerprint: consent(t, m, "example"), Uninstall: true}
		if len(m.MonitorSnapshot(t.Context()).Plugins) != 1 {
			t.Fatal("missing installed plugin")
		}
		m.channels = map[channelKey]*channelProcess{key: proc}
		if _, err := m.Configure(t.Context(), remove); err == nil || !proc.draining {
			t.Fatal("uninstalled before cleanup was confirmed")
		}
		if _, err := os.Stat(manifest); err != nil {
			t.Fatal("package deleted before shutdown", err)
		}
		if plugins := m.MonitorSnapshot(t.Context()).Plugins; len(plugins) != 1 || plugins[0].Enabled {
			t.Fatal("failed uninstall should stay visible without a grant")
		}
		close(rpc.reaped)
		if _, err := m.Configure(t.Context(), remove); err != nil || m.hasChannelProcess("example") {
			t.Fatal("late cleanup did not release the channel", err)
		}
	})
}
