package provider

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

const fakeTeamHub = `#!/bin/sh
id=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--operation-id" ]; then id="$2"; fi
  shift
done
cat > /dev/null
calls=$(cat "$FAKE_DIR/calls" 2>/dev/null || echo 0)
calls=$((calls + 1))
echo "$calls" > "$FAKE_DIR/calls"
echo "$id" >> "$FAKE_DIR/ids"
posted() { [ -f "$FAKE_DIR/room" ] && while read -r line; do [ "$line" = "$id" ] && return 0; done < "$FAKE_DIR/room"; return 1; }
post() { if posted; then echo "Already accepted"; else echo "$id" >> "$FAKE_DIR/room"; echo "Message accepted"; fi; echo "Target   --room room-1"; }
case "$FAKE_MODE" in
  ok) post ;;
  usage) echo "usage error" >&2; exit 2 ;;
  down) echo "network down" >&2; exit 1 ;;
  flaky) if [ "$calls" -eq 1 ]; then echo "timeout" >&2; exit 1; fi; post ;;
  lost_ack) post > /dev/null; if [ "$calls" -eq 1 ]; then echo "connection reset" >&2; exit 1; fi; post ;;
esac
`

func finalReplyFixture(t *testing.T, mode string) (OperationSpec, map[string]string, string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "teamhub"), []byte(fakeTeamHub), 0o700); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	config := filepath.Join(state, "config.json")
	if err := os.WriteFile(config, []byte(`{"version":1,"default_profile":"runtime","profiles":{"runtime":{"scope":{"kind":"room","id":"room-1"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := OperationSpec{TaskID: "op-1", TeamHubCLIBin: bin, WorkingDirectory: state}
	environment := map[string]string{"TEAMHUB_CONFIG": config, "PATH": os.Getenv("PATH"), "FAKE_DIR": state, "FAKE_MODE": mode}
	return spec, environment, state
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	content, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(content))
}

func TestFinalReplyDelivery(t *testing.T) {
	saved := finalReplyBackoff
	finalReplyBackoff = []time.Duration{0, 0}
	t.Cleanup(func() { finalReplyBackoff = saved })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cases := []struct {
		mode   string
		failed bool
		calls  int
		posted int
	}{
		{mode: "ok", calls: 1, posted: 1},
		{mode: "usage", failed: true, calls: 1, posted: 0},
		{mode: "down", failed: true, calls: 3, posted: 0},
		{mode: "flaky", calls: 2, posted: 1},
		{mode: "lost_ack", calls: 2, posted: 1},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			spec, environment, state := finalReplyFixture(t, tc.mode)
			err := deliverFinalReply(context.Background(), logger, spec, environment, "  hello  ")
			if (err != nil) != tc.failed {
				t.Fatalf("error = %v, want failed=%v", err, tc.failed)
			}
			ids := lines(t, filepath.Join(state, "ids"))
			if len(ids) != tc.calls {
				t.Fatalf("calls = %d, want %d", len(ids), tc.calls)
			}
			for _, id := range ids {
				if id != stableEventID("reply", "op-1") {
					t.Fatalf("operation id = %q", id)
				}
			}
			if posted := len(lines(t, filepath.Join(state, "room"))); posted != tc.posted {
				t.Fatalf("room copies = %d, want %d", posted, tc.posted)
			}
		})
	}
	spec, environment, _ := finalReplyFixture(t, "ok")
	delete(environment, "TEAMHUB_CONFIG")
	if deliverFinalReply(context.Background(), logger, spec, environment, "hello") == nil {
		t.Fatal("missing TeamHub CLI configuration must fail")
	}
}

func TestRoomDeliveryNeedsAcceptedSend(t *testing.T) {
	_, environment, _ := finalReplyFixture(t, "ok")
	call := func(id, command string) native.Event {
		return native.Event{Kind: native.EventToolCall, InvocationID: id, Input: map[string]any{"command": command}}
	}
	output := func(id, status, text string) native.Event {
		return native.Event{Kind: native.EventToolOutput, InvocationID: id, Status: status, Output: text}
	}
	accepted := "Message accepted\nTarget   --room room-1\nMessage  msg-1"
	cases := []struct {
		name   string
		events []native.Event
		want   bool
	}{
		{"accepted", []native.Event{call("a", "teamhub message send --text hi"), output("a", "completed", accepted)}, true},
		{"bash wrapper", []native.Event{call("a", `bash -lc "teamhub message send --text hi"`), output("a", "completed", accepted)}, true},
		{"call without result", []native.Event{call("a", "teamhub message send --text hi")}, false},
		{"cli refused", []native.Event{call("a", "teamhub message send --text hi"), output("a", "failed", "TeamHub rejected the message")}, false},
		{"mention only", []native.Event{call("a", `echo "teamhub message send"`), output("a", "completed", accepted)}, false},
		{"other room", []native.Event{call("a", "teamhub message send --room room-2 --text hi"), output("a", "completed", "Message accepted\nTarget   --room room-2")}, false},
		{"room prefix", []native.Event{call("a", "teamhub message send --room room-10 --text hi"), output("a", "completed", "Message accepted\nTarget   --room room-10")}, false},
		{"room in text", []native.Event{call("a", "teamhub message send --text hi"), output("a", "completed", "Message accepted\nTarget   --room room-2\nMessage  says --room room-1")}, false},
		{"other call result", []native.Event{call("a", "teamhub message send --text hi"), output("b", "completed", accepted)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			delivery := newRoomDelivery(environment)
			for _, event := range tc.events {
				delivery.observe(event)
			}
			if delivery.delivered != tc.want {
				t.Fatalf("delivered = %v, want %v", delivery.delivered, tc.want)
			}
		})
	}
}
