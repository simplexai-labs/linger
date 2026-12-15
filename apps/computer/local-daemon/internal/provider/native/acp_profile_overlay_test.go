package native

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDeepseekProfileOverlayIsPrivateAndScoped(t *testing.T) {
	base := t.TempDir()
	dir, args, err := prepareACPProfileOverlay("acp", "/opt/deepseek/dsh", base, []string{"--profile", "acp"})
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 4 || !slices.Equal(args[:2], []string{"--profile", "acp"}) || args[2] != "--patch" {
		t.Fatalf("args=%v", args)
	}
	info, err := os.Stat(args[3])
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("overlay info=%v err=%v", info, err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("overlay directory info=%v err=%v", dirInfo, err)
	}
	content, err := os.ReadFile(args[3])
	if err != nil {
		t.Fatal(err)
	}
	for _, plugin := range []string{"agent-instructions", "skill", "tool-skill", "commands", "goal", "plan-mode"} {
		if !strings.Contains(string(content), "- id: "+plugin+"\n  disabled: true") {
			t.Fatalf("overlay does not disable %q", plugin)
		}
	}
	if filepath.Dir(args[3]) != dir {
		t.Fatalf("overlay path=%q dir=%q", args[3], dir)
	}

	otherDir, otherArgs, err := prepareACPProfileOverlay("antigravity", "/opt/antigravity/agy", base, []string{"acp"})
	if err != nil || otherDir != "" || !slices.Equal(otherArgs, []string{"acp"}) {
		t.Fatalf("other provider dir=%q args=%v err=%v", otherDir, otherArgs, err)
	}
}

func TestDeepseekProfileOverlayReleasedWithProcess(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	proc, err := startACPProcess(
		NewInvocation(executable, nil),
		[]string{"--profile", "acp"},
		t.TempDir(), "acp", "DeepSeek Harness", nil, nil, t.TempDir(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if proc.launchDir == "" {
		t.Fatal("DeepSeek launch has no private overlay directory")
	}
	if !proc.stop() {
		t.Fatal("DeepSeek process tree did not stop cleanly")
	}
	if _, err := os.Stat(proc.launchDir); !os.IsNotExist(err) {
		t.Fatalf("overlay directory remains at %q: %v", proc.launchDir, err)
	}
}
