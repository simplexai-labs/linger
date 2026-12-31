package native

import (
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

func TestClaudePolicyUnconditionallyBlocksPrivilegeElevation(t *testing.T) {
	t.Parallel()
	policy := &ClaudeToolPolicy{ReviewPermissions: false}

	if got := policy.denyReason("Bash", map[string]any{"command": "sudo apt-get update"}, ""); got != permission.SystemPrivilegeElevationMessage {
		t.Fatalf("denyReason(sudo) = %q, want SystemPrivilegeElevationMessage", got)
	}
	if got := policy.denyReason("Bash", map[string]any{"command": `osascript -e 'do shell script "id" with administrator privileges'`}, ""); got != permission.SystemPrivilegeElevationMessage {
		t.Fatalf("denyReason(osascript admin) = %q, want SystemPrivilegeElevationMessage", got)
	}
	if got := policy.denyReason("Bash", map[string]any{"command": `git commit -m "avoid sudo"`}, ""); got != "" {
		t.Fatalf("denyReason(benign git commit) = %q, want empty", got)
	}
}

func TestAntigravityShellGuardUnconditionallyBlocksPrivilegeElevation(t *testing.T) {
	t.Parallel()

	if got := antigravityShellTextProblem("darwin", "sudo launchctl load /Library/LaunchDaemons/x.plist", nil); got != permission.SystemPrivilegeElevationMessage {
		t.Fatalf("darwin sudo = %q, want SystemPrivilegeElevationMessage", got)
	}
	if got := antigravityShellTextProblem("windows", "Start-Process powershell -Verb:RunAs", nil); got != permission.PowerShellPrivilegeElevationMessage {
		t.Fatalf("windows Start-Process -Verb:RunAs = %q, want PowerShellPrivilegeElevationMessage", got)
	}
	if got := antigravityShellTextProblem("windows", `[System.Diagnostics.ProcessStartInfo]@{ FileName = 'cmd'; Verb = 'runas' }`, nil); got != permission.PowerShellPrivilegeElevationMessage {
		t.Fatalf("windows ProcessStartInfo hashtable = %q, want PowerShellPrivilegeElevationMessage", got)
	}
	if got := antigravityShellTextProblem("windows", `git commit -m "block .Verb = 'runas'"`, nil); got != "" {
		t.Fatalf("windows benign commit = %q, want empty", got)
	}
}
