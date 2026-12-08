package lingercontext

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestFindPublishedFileInRetainedPlayground(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	// Historical scopes need not retain folders on disk.
	for i := range maxPublishedFileFolders + 1 {
		id := fmt.Sprintf("old-task-%d", i)
		body, err := json.Marshal(alterScope(id, "room-1"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.store.db.ExecContext(t.Context(), "INSERT INTO shared_task_scopes VALUES (?, ?)", id, string(body)); err != nil {
			t.Fatal(err)
		}
	}
	alter := applyScoped(t, fixture.store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	taskFolder := PlaygroundFolder{TaskID: "task-1", OriginRoomID: "room-1"}
	folder, err := fixture.store.PlaygroundDirectory(t.Context(), "tenant-1", "agent-1", taskFolder)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("published report")
	filename := "report.txt"
	output := filepath.Join(folder, filename)
	if err := os.WriteFile(filepath.Join(alter.WorkspacePath, "playground", "task-1", filename), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.reopen(t)
	digest := sha256.Sum256(content)
	lookup := PublishedFileLookup{
		TenantID: "tenant-1", AgentID: "agent-1", RoomID: "room-1",
		Filename: filename, SHA256: hex.EncodeToString(digest[:]), SizeBytes: int64(len(content)),
	}
	if got := fixture.store.FindPublishedFile(t.Context(), lookup); got != output {
		t.Fatalf("retained publication lookup = %q, want %q", got, output)
	}

	other := lookup
	other.RoomID = "room-2"
	if got := fixture.store.FindPublishedFile(t.Context(), other); got != "" {
		t.Fatalf("another Room resolved %q", got)
	}
	other = lookup
	other.Filename = "../report.txt"
	if got := fixture.store.FindPublishedFile(t.Context(), other); got != "" {
		t.Fatalf("unsafe filename resolved %q", got)
	}
	dependencyCopy := filepath.Join(folder, "node_modules", filename)
	if err := os.Mkdir(filepath.Dir(dependencyCopy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dependencyCopy, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fixture.store.FindPublishedFile(t.Context(), lookup); got != output {
		t.Fatalf("dependency directory interfered with lookup: %q", got)
	}

	duplicate := filepath.Join(folder, "another", filename)
	if err := os.Mkdir(filepath.Dir(duplicate), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(duplicate, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fixture.store.FindPublishedFile(t.Context(), lookup); got != "" {
		t.Fatalf("ambiguous publication resolved %q", got)
	}
	if err := os.Remove(duplicate); err != nil {
		t.Fatal(err)
	}
	content[0] = 'P'
	if err := os.WriteFile(output, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fixture.store.FindPublishedFile(t.Context(), lookup); got != "" {
		t.Fatalf("modified file resolved %q", got)
	}
}
