package provider

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDSHTeamHubCLIDirectoryRejectsEmptyAndRelativeBases(t *testing.T) {
	if got := dshTeamHubCLIDirectory("", ""); got != "" {
		t.Fatalf("empty bases resolved to %q", got)
	}
	if got := dshTeamHubCLIDirectory("relative-daemon", "relative-cli"); got != "" {
		t.Fatalf("relative bases resolved to %q", got)
	}
}

func TestDSHTeamHubCLIDirectoryAcceptsAbsoluteBundle(t *testing.T) {
	root := t.TempDir()
	cli := filepath.Join(root, "teamhub-cli")
	if err := os.MkdirAll(cli, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cli, "teamhub.exe"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dshTeamHubCLIDirectory("", cli); got != cli {
		t.Fatalf("directory = %q, want %q", got, cli)
	}
}
