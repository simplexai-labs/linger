package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
)

// ACP guarantees stdio. Only expose the Computer's own loopback transport
// through the fallback. In particular, do not relay arbitrary remote URLs
// or turn HTTP authorization headers into child process arguments.
func (c acpCapabilities) mcpServers(servers []any) ([]any, error) {
	for i, raw := range servers {
		s := raw.(map[string]any)
		kind, _ := s["type"].(string)
		if kind == "" || (kind == "http" && c.MCPHTTP) || (kind == "sse" && c.MCPSSE) {
			continue
		}
		endpoint, _ := s["url"].(string)
		headers, _ := s["headers"].([]any)
		if kind != "http" || !localMCPEndpoint(endpoint) || len(headers) != 0 {
			return nil, fmt.Errorf("MCP server %s requires unsupported %s transport", s["name"], kind)
		}
		exe, err := os.Executable()
		if err != nil {
			return nil, errors.New("cannot locate the Computer MCP bridge")
		}
		servers[i] = map[string]any{
			"name":    s["name"],
			"command": exe,
			"args":    []string{"--acp-mcp-stdio"},
			"env":     acpPairs(map[string]any{"LINGER_ACP_MCP_ENDPOINT": endpoint}),
		}
	}
	return servers, nil
}

func localMCPEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == "http" && u.User == nil && u.Port() != "" && net.ParseIP(u.Hostname()).IsLoopback()
}

// ServeACPMCPStdio forwards newline-delimited JSON-RPC to one local
// Streamable HTTP server. The endpoint is deliberately absent from argv.
// Requests run concurrently, so a cancellation reaches a call in progress.
func ServeACPMCPStdio(endpoint string, in io.Reader, out io.Writer) error {
	if !localMCPEndpoint(endpoint) {
		return errors.New("invalid local MCP endpoint")
	}
	// The local server bounds each tool and the Agent owns this process. Closed
	// input ends every call, so a time limit here could only cut one short.
	ctx, cancel := context.WithCancel(context.Background())
	b := &acpMCPBridge{ctx: ctx, endpoint: endpoint, out: out, client: http.Client{
		Transport:     &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	var calls sync.WaitGroup
	defer b.client.CloseIdleConnections()
	defer calls.Wait()
	defer cancel()
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, 16<<20)
	for scanner.Scan() {
		body := bytes.Clone(scanner.Bytes())
		var request acpFrame
		if err := json.Unmarshal(body, &request); err != nil {
			return errors.New("invalid MCP request")
		}
		// Later messages need the session that initialize opens.
		// Notifications carry no reply to wait for and must keep their order.
		if request.Method == "initialize" || len(request.ID) == 0 {
			b.forward(body, request.ID)
		} else {
			calls.Go(func() { b.forward(body, request.ID) })
		}
	}
	return scanner.Err()
}

type acpMCPBridge struct {
	ctx      context.Context
	client   http.Client
	endpoint string

	mu      sync.Mutex // Guards out and session.
	out     io.Writer
	session string
}

func (b *acpMCPBridge) reply(message any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return json.NewEncoder(b.out).Encode(message)
}

func (b *acpMCPBridge) forward(body []byte, id json.RawMessage) {
	if b.exchange(body, &id); len(id) > 0 && b.ctx.Err() == nil {
		// A failed exchange can already have had side effects. Never replay it.
		_ = b.reply(map[string]any{"jsonrpc": "2.0", "id": id, "error": acpError{Code: -32000, Message: "Local MCP response unavailable. Verify the outcome before retrying."}})
	}
}

// exchange clears id once the request is answered. It forwards progress frames,
// but never answers a completed call twice, even if its SSE stream then breaks.
func (b *acpMCPBridge) exchange(body []byte, id *json.RawMessage) {
	req, err := http.NewRequestWithContext(b.ctx, http.MethodPost, b.endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	b.mu.Lock()
	session := b.session
	b.mu.Unlock()
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	b.mu.Lock()
	if opened := resp.Header.Get("Mcp-Session-Id"); ok && opened != "" {
		b.session = opened
	} else if resp.StatusCode == http.StatusNotFound && b.session == session {
		b.session = ""
	}
	b.mu.Unlock()
	if !ok {
		return
	}
	_ = readMCPFrames(resp, func(data []byte) error {
		var frame acpFrame
		if json.Unmarshal(data, &frame) != nil {
			return errors.New("invalid MCP frame")
		}
		if frame.Method == "" {
			if len(frame.ID) == 0 || !bytes.Equal(*id, frame.ID) || (frame.Error == nil && len(frame.Result) == 0) {
				return errors.New("unexpected MCP reply")
			}
			*id = nil
		}
		return b.reply(json.RawMessage(data))
	})
}

func readMCPFrames(resp *http.Response, emit func([]byte) error) error {
	const limit = 16 << 20
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		lines := bufio.NewScanner(resp.Body)
		lines.Buffer(nil, limit)
		var data bytes.Buffer
		for lines.Scan() {
			line := lines.Text()
			if strings.HasPrefix(line, "data:") {
				data.WriteString(strings.TrimPrefix(line, "data:"))
				data.WriteByte('\n')
				if data.Len() > limit {
					return errors.New("MCP event too large")
				}
			} else if line == "" && data.Len() != 0 {
				if err := emit(data.Bytes()); err != nil {
					return err
				}
				data.Reset()
			}
		}
		return lines.Err()
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return errors.New("invalid MCP response")
	}
	return emit(body)
}

func acpServerNames(servers map[string]any) []string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// acpMCPServers turns the Operation's {"mcpServers":{...}} document into
// ACP's server list: stdio servers with name/value environment pairs, and
// HTTP servers with name/value headers.
func acpMCPServers(config json.RawMessage) ([]any, error) {
	_, servers, ok := decodeMCPDocument(config)
	if !ok {
		return nil, errors.New("MCP configuration must be an object with an mcpServers object")
	}
	names := acpServerNames(servers)
	out := make([]any, 0, len(names))
	for _, name := range names {
		server, ok := servers[name].(map[string]any)
		if name == "" || !ok {
			return nil, errors.New("MCP server requires a name and object configuration")
		}
		kind, _ := server["type"].(string)
		url, _ := server["url"].(string)
		command, _ := server["command"].(string)
		switch {
		case command != "":
			args := []any{}
			if list, ok := server["args"].([]any); ok {
				args = list
			}
			out = append(out, map[string]any{"name": name, "command": command, "args": args, "env": acpPairs(server["env"])})
		case url != "":
			if kind == "" || strings.EqualFold(kind, "streamable-http") {
				kind = "http"
			}
			out = append(out, map[string]any{"type": strings.ToLower(kind), "name": name, "url": url, "headers": acpPairs(server["headers"])})
		default:
			return nil, fmt.Errorf("MCP server %s has neither a command nor a URL", name)
		}
	}
	return out, nil
}

func acpPairs(value any) []any {
	object, _ := value.(map[string]any)
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([]any, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, map[string]any{"name": key, "value": fmt.Sprint(object[key])})
	}
	return pairs
}
