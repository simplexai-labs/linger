package native

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
	var out bytes.Buffer
	err := ServeACPMCPStdio(server.URL, strings.NewReader(`{"id":1,"method":"initialize"}
{"method":"notifications/initialized"}
{"id":2,"method":"tools/list"}
`), &out)
	if err != nil || out.String() != "{\"id\":1,\"result\":{}}\n{\"id\":2,\"result\":{}}\n" {
		t.Fatalf("%q: %v", out.String(), err)
	}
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
	var out bytes.Buffer
	err := ServeACPMCPStdio(srv.URL, strings.NewReader("{\"method\":\"notice\"}\n{\"id\":1}\n{\"id\":2}\n{\"id\":20}\n{\"id\":3}\n"), &out)
	if err != nil || strings.Count(out.String(), "\"error\"") != 3 || !strings.Contains(out.String(), "\"id\":2,") || !strings.HasSuffix(out.String(), "{\"id\":3,\"result\":{}}\n") {
		t.Fatalf("%s %v", out.String(), err)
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
	var out bytes.Buffer
	err := ServeACPMCPStdio(srv.URL, strings.NewReader(`{"method":"notice"}
{"id":1}
{"id":2}
{"id":3}
{"id":4}
`), &out)
	if err != nil || strings.Count(out.String(), `"error"`) != 3 || strings.Count(out.String(), "\n") != 4 || !strings.HasSuffix(out.String(), "{\"id\":4,\"result\":{}}\n") {
		t.Fatalf("%s %v", out.String(), err)
	}
}
