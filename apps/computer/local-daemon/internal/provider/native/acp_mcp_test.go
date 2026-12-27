package native

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// startACPBridge speaks to one bridge like an Agent does. finish closes the
// Agent's side and reports how the bridge ended.
func startACPBridge(t *testing.T, endpoint string) (send func(string), receive func() string, finish func() error) {
	t.Helper()
	in, agentIn := io.Pipe()
	agentOut, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- ServeACPMCPStdio(endpoint, in, out) }()
	t.Cleanup(func() { _, _ = agentIn.Close(), agentOut.Close() })
	replies := bufio.NewReader(agentOut)
	send = func(line string) {
		t.Helper()
		if _, err := io.WriteString(agentIn, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	receive = func() string {
		t.Helper()
		line, err := replies.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(line, "\n")
	}
	finish = func() error {
		t.Helper()
		_ = agentIn.Close()
		// Closing the input must finish the bridge even if the Agent stops reading.
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("the bridge outlived its Agent")
			return nil
		}
	}
	return send, receive, finish
}

func TestACPTransportNegotiationAndToolIsolation(t *testing.T) {
	const raw = `{"mcpServers":{"app":{"type":"http","url":"http://127.0.0.1:8888/private"},"other":{"command":"other"}}}`
	for _, httpCap := range []bool{false, true} {
		servers, err := acpMCPServers(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		selected, err := (acpCapabilities{MCPHTTP: httpCap}).mcpServers(servers)
		if err != nil || selected[1].(map[string]any)["command"] != "other" {
			t.Fatal(err)
		}
		app := selected[0].(map[string]any)
		if httpCap {
			if app["type"] != "http" {
				t.Fatal("HTTP capability ignored")
			}
		} else if args, ok := app["args"].([]string); !ok || len(args) != 1 || args[0] != "--acp-mcp-stdio" || app["url"] != nil || app["env"] == nil {
			t.Fatal("expected stdio with a private endpoint")
		}
	}
	for _, target := range []string{"https://example.org", "http://127.0.0.1@remote.invalid:8090", "file:///test"} {
		if _, err := (acpCapabilities{}).mcpServers([]any{map[string]any{"type": "http", "url": target}}); err == nil {
			t.Fatal(target)
		}
	}
	private, err := acpMCPServers(json.RawMessage(`{"mcpServers":{"test":{"url":"http://127.0.0.1:8080/mcp","headers":{"Authorization":"test"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (acpCapabilities{}).mcpServers(private); err == nil {
		t.Fatal("must not forward protected HTTP endpoints via stdio")
	}
	d := &acpDialect{ID: "external"}
	args := d.input(json.RawMessage(`{"CommandLine":"example"}`))
	if args["command"] != nil || d.activity("run_command", "other", args) != ActivityTool {
		t.Fatal("provider aliases leaked")
	}
	if d.activity("run_command", "execute", args) != ActivityCommand {
		t.Fatal("standard ACP classification lost")
	}
}

func TestACPMCPStdioForwardsStreamableHTTP(t *testing.T) {
	n := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n > 1 && r.Header.Get("Mcp-Session-Id") != "one" {
			t.Error("missing session")
		}
		switch n {
		case 1:
			w.Header().Set("Mcp-Session-Id", "one")
			_, _ = w.Write([]byte("{\n\"id\":1,\"result\":{}\n}"))
		case 2:
			w.WriteHeader(http.StatusAccepted)
		case 3:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message\ndata: {\"id\":2,\ndata: \"result\":{}}\n\n"))
		default:
			t.Error("duplicate exchange")
		}
	}))
	defer server.Close()
	send, receive, finish := startACPBridge(t, server.URL)
	send(`{"id":1,"method":"initialize"}`)
	if got := receive(); got != `{"id":1,"result":{}}` {
		t.Fatal(got)
	}
	send(`{"method":"notifications/initialized"}`)
	send(`{"id":2,"method":"tools/list"}`)
	if got := receive(); got != `{"id":2,"result":{}}` {
		t.Fatal(got)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
}

func TestACPMCPStdioKeepsServingDuringACall(t *testing.T) {
	entered := make(chan struct{}, 2)
	cancelled := make(chan struct{})
	abandoned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request acpFrame
		_ = json.NewDecoder(r.Body).Decode(&request)
		switch string(request.ID) {
		case "":
			close(cancelled)
			w.WriteHeader(http.StatusAccepted)
			return
		case "1":
			entered <- struct{}{}
			<-cancelled
		case "3":
			entered <- struct{}{}
			<-r.Context().Done()
			close(abandoned)
			return
		}
		_, _ = w.Write([]byte(`{"id":` + string(request.ID) + `,"result":{}}`))
	}))
	defer server.Close()
	send, receive, finish := startACPBridge(t, server.URL)
	send(`{"id":1,"method":"tools/call"}`)
	<-entered
	send(`{"id":2,"method":"ping"}`)
	if got := receive(); got != `{"id":2,"result":{}}` {
		t.Fatalf("a second request waited for the first: %s", got)
	}
	send(`{"method":"notifications/cancelled","params":{"requestId":1}}`)
	if got := receive(); got != `{"id":1,"result":{}}` {
		t.Fatal(got)
	}
	send(`{"id":3,"method":"tools/call"}`)
	<-entered
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	<-abandoned
}

func TestMCPStdioRecoversBetweenTurnsWithoutReplay(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			w.Header().Set("Mcp-Session-Id", "old")
			w.WriteHeader(http.StatusAccepted)
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 3:
			w.WriteHeader(http.StatusBadGateway)
		case 4:
			w.WriteHeader(http.StatusNotFound)
		case 5:
			if r.Header.Get("Mcp-Session-Id") != "" {
				t.Error("reused stale session")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":3,\"result\":{}}\n\ndata: {\"id\":4}"))
		default:
			t.Error("request was replayed")
		}
	}))
	defer srv.Close()
	send, receive, finish := startACPBridge(t, srv.URL)
	send(`{"method":"notice"}`)
	for _, id := range []string{"1", "2", "20"} {
		send(`{"id":` + id + `}`)
		if got := receive(); !strings.Contains(got, `"error"`) || !strings.Contains(got, `"id":`+id+`,`) {
			t.Fatal(got)
		}
	}
	send(`{"id":3}`)
	if got := receive(); got != `{"id":3,"result":{}}` {
		t.Fatal(got)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
}

func TestACPMCPStdioIsolatesFailedExchanges(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1, 2:
			w.WriteHeader(http.StatusTooManyRequests)
		case 3:
			w.WriteHeader(http.StatusOK)
		case 4:
			_, _ = w.Write([]byte("bad"))
		case 5:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":4,\"result\":{}}\n\ndata: bad\n\n"))
		default:
			t.Error("unexpected replay")
		}
	}))
	defer srv.Close()
	send, receive, finish := startACPBridge(t, srv.URL)
	send(`{"method":"notice"}`)
	for _, id := range []string{"1", "2", "3"} {
		send(`{"id":` + id + `}`)
		if got := receive(); !strings.Contains(got, `"error"`) || !strings.Contains(got, `"id":`+id+`,`) {
			t.Fatal(got)
		}
	}
	send(`{"id":4}`)
	if got := receive(); got != `{"id":4,"result":{}}` {
		t.Fatal(got)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
}
