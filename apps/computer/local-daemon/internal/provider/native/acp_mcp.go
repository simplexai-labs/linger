package native

import (
	"bufio"
	"bytes"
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
	"time"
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
func ServeACPMCPStdio(endpoint string, in io.Reader, out io.Writer) error {
	if !localMCPEndpoint(endpoint) {
		return errors.New("invalid local MCP endpoint")
	}
	client := http.Client{
		Timeout:       5 * time.Minute,
		Transport:     &http.Transport{ResponseHeaderTimeout: 5 * time.Minute},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	session := ""
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, 16<<20)
	for scanner.Scan() {
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(scanner.Bytes()))
		if err != nil || !json.Valid(scanner.Bytes()) {
			return errors.New("invalid MCP request")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		var request struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			return errors.New("invalid MCP request")
		}
		// Forward progress frames, but never answer a completed call twice,
		// even if its SSE stream subsequently breaks.
		var writeErr error
		resp, err := client.Do(req)
		if err == nil {
			if resp.StatusCode == http.StatusNotFound {
				session = ""
			}
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
					session = id
				}
				_ = readMCPFrames(resp, func(data []byte) error {
					var frame acpFrame
					if json.Unmarshal(data, &frame) != nil {
						return errors.New("invalid MCP frame")
					}
					if frame.Method == "" {
						if len(frame.ID) == 0 || !bytes.Equal(request.ID, frame.ID) || (frame.Error == nil && len(frame.Result) == 0) {
							return errors.New("unexpected MCP reply")
						}
						request.ID = nil
					}
					writeErr = json.NewEncoder(out).Encode(json.RawMessage(data))
					return writeErr
				})
			}
			_ = resp.Body.Close()
		}
		if writeErr != nil {
			return writeErr
		}
		if len(request.ID) > 0 {
			// A failed exchange can already have had side effects. Never replay it.
			if err := json.NewEncoder(out).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": acpError{Code: -32000, Message: "Local MCP response unavailable. Verify the outcome before retrying."}}); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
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
