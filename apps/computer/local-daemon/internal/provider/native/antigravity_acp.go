package native

import (
	"context"
	"encoding/json"
)

// antigravityAPIKeyEnv are the variables Antigravity reads a Gemini API key
// from when the Google sign-in is absent.
var antigravityAPIKeyEnv = []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}

// acpOpenSession runs open; when Antigravity reports that it needs
// authentication and the environment carries a Gemini API key, it selects
// the API-key method once and runs open again. A Google sign-in is used
// as is, so a key in the environment never replaces it.
func acpOpenSession(ctx context.Context, conn *acpConn, env map[string]string, open func() (json.RawMessage, error)) (json.RawMessage, error) {
	raw, err := open()
	if !acpNeedsAuth(err) || !antigravityHasAPIKey(env) {
		return raw, err
	}
	if _, authErr := conn.call(ctx, "authenticate", map[string]any{"methodId": "gemini-api-key"}); authErr != nil {
		return nil, err
	}
	return open()
}

func antigravityHasAPIKey(env map[string]string) bool {
	for _, key := range antigravityAPIKeyEnv {
		if env[key] != "" {
			return true
		}
	}
	return false
}
