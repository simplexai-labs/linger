package native

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

func TestToolReviewClassifiesPowerShellCaseInsensitively(t *testing.T) {
	for _, tool := range []string{"pwsh", "PowerShell", "powershell", "PWSH"} {
		request := toolReview("zcode", tool, true, map[string]any{"command": "Get-ChildItem"}, t.TempDir())
		if request.Action.Tool != "PowerShell" || request.Action.Surface != "shell" {
			t.Fatalf("tool %q produced action %+v", tool, request.Action)
		}
	}
}

func TestDSHDescriptiveExecuteTitleStillReviewsCommand(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "review.py"), []byte("print('reviewed')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	capture := &permissionCaptureRequester{}
	turn := &dshTurn{
		proc: &dshProcess{conn: newACPConn(io.Discard, nil)}, runCtx: t.Context(), sessionID: "session-1",
		spec: RunSpec{Dir: workspace, PermissionReviewer: &permission.Reviewer{Requester: capture, Timeout: time.Second}},
	}
	turn.permission(acpFrame{
		ID:     json.RawMessage(`"permission-1"`),
		Params: json.RawMessage(`{"sessionId":"session-1","toolCall":{"toolCallId":"call-1","title":"Run command","kind":"execute","rawInput":{"command":"python review.py"}},"options":[{"optionId":"allow-once","kind":"allow_once"}]}`),
	})
	action, _ := capture.request["action"].(map[string]any)
	if action["tool"] != "Bash" || action["command"] != "python review.py" {
		t.Fatalf("descriptive execute action = %#v", action)
	}
	if capture.request["evidence"] == nil {
		t.Fatal("descriptive execute omitted script evidence")
	}
}
