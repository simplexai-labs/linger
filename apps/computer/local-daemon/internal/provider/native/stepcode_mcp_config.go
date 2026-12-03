package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

const stepcodeConfigLimit = 4 << 20

var stepcodeServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// stepcodeProjectMCP writes the Operation-owned MCP set into StepCode's private
// global config. The SDK accepts per-query MCP only as an inert warning, so the
// process must see the servers before startup. Every other setting is preserved.
func stepcodeProjectMCP(privateRoot string, raw json.RawMessage) error {
	if privateRoot == "" || !filepath.IsAbs(privateRoot) {
		return errors.New("Stepcode config root must be absolute")
	}
	if err := privatefs.EnsureDir(privateRoot); err != nil {
		return fmt.Errorf("prepare Stepcode config root: %w", err)
	}
	_, servers, ok := decodeMCPDocument(mcpNamespace(raw))
	if !ok {
		return errors.New("Stepcode MCP configuration must be an object with an mcpServers object")
	}
	projected := make(map[string]any, len(servers))
	for name, value := range servers {
		server, ok := value.(map[string]any)
		if !stepcodeServerNamePattern.MatchString(name) || !ok {
			return errors.New("Stepcode MCP server requires a supported name and object configuration")
		}
		converted, err := stepcodeProjectMCPServer(server)
		if err != nil {
			return fmt.Errorf("Stepcode MCP server %s: %w", name, err)
		}
		projected[name] = converted
	}
	path := filepath.Join(privateRoot, "config.toml")
	data, err := privatefs.ReadFile(path, stepcodeConfigLimit)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read Stepcode configuration: %w", err)
	}
	config := map[string]any{}
	if len(data) > 0 {
		if err := toml.Unmarshal(data, &config); err != nil {
			return fmt.Errorf("decode Stepcode configuration: %w", err)
		}
	}
	config["mcp_servers"] = projected
	// The inherited user config may enable unattended full access. A Linger
	// turn always keeps the permission callback and denies non-interactive use.
	config["permissionPreset"] = "ask"
	config["permissionMode"] = "ask"
	config["approvalMode"] = "confirm"
	config["nonInteractiveApproval"] = "deny"
	config["noninteractiveApproval"] = "deny"
	config["autoResume"] = false
	config["autopilot"] = false
	config["fullAccessAcknowledged"] = false
	encoded, err := toml.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode Stepcode configuration: %w", err)
	}
	if err := privatefs.WriteFile(path, encoded, false); err != nil {
		return fmt.Errorf("write Stepcode configuration: %w", err)
	}
	return nil
}

func stepcodeProjectMCPServer(server map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(server))
	for key, value := range server {
		switch key {
		case "type", "headers", "tools", "prompts", "resources":
			continue
		case "command", "args", "cwd", "url", "transport", "env", "bearer_token_env_var",
			"http_headers", "env_http_headers", "enabled", "tool_timeout_sec", "startup_timeout_sec",
			"enabled_tools", "disabled_tools", "shared", "oauth":
			out[key] = codexTOMLValue(value)
		}
	}
	kind, _ := server["type"].(string)
	command, _ := out["command"].(string)
	url, _ := out["url"].(string)
	switch strings.ToLower(kind) {
	case "", "stdio":
		if command == "" || url != "" {
			return nil, errors.New("stdio MCP requires command and forbids url")
		}
	case "http":
		if url == "" || command != "" {
			return nil, errors.New("HTTP MCP requires url and forbids command")
		}
	case "sse":
		if url == "" || command != "" {
			return nil, errors.New("SSE MCP requires url and forbids command")
		}
		out["transport"] = "sse"
	default:
		return nil, fmt.Errorf("unsupported MCP transport %q", kind)
	}
	if headers, present := server["headers"]; present {
		if _, exists := out["http_headers"]; !exists {
			out["http_headers"] = codexTOMLValue(headers)
		}
	}
	return out, nil
}
