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
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusNotFound {
			// A parked bridge can be unbound between turns. Never replay a tool call.
			if resp != nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusNotFound {
					session = ""
				}
			}
			var reqID struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal(scanner.Bytes(), &reqID) == nil && len(reqID.ID) > 0 {
				if err := json.NewEncoder(out).Encode(map[string]any{"jsonrpc": "2.0", "id": reqID.ID, "error": map[string]any{"code": -32000, "message": "Local MCP server unavailable"}}); err != nil {
					return err
				}
			}
			continue
		}
		if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
			session = id
		}
		err = writeMCPFrames(resp, out)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
	}
	return scanner.Err()
}

func writeMCPFrames(resp *http.Response, out io.Writer) error {
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("local MCP server returned %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	const limit = 16 << 20
	emit := func(b []byte) error {
		var line bytes.Buffer
		if err := json.Compact(&line, b); err != nil {
			return err
		}
		line.WriteByte('\n')
		_, err := line.WriteTo(out)
		return err
	}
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
