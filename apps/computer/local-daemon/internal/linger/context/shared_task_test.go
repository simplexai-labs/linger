package lingercontext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/workspace"
)

const (
	testMetaKey  = `["meta","agent-1","room","room-1"]`
	testAlterKey = `["alter_ego","agent-1","task-1"]`
)

type sharedTaskFixture struct {
	database string
	views    string
	tasks    string
	store    *ViewStore
}

func openSharedTaskFixture(t *testing.T) *sharedTaskFixture {
	t.Helper()
	root := t.TempDir()
	fixture := &sharedTaskFixture{
		database: filepath.Join(root, "context-views.sqlite"),
		views:    filepath.Join(root, "context-views"),
		tasks:    filepath.Join(root, "t"),
	}
	fixture.reopen(t)
	return fixture
}

func (f *sharedTaskFixture) reopen(t *testing.T) {
	t.Helper()
	store, err := OpenViewStore(f.database, f.views, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.shared.poll = 50 * time.Millisecond
	if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(f.tasks)); err != nil {
		t.Fatal(err)
	}
	f.store = store
	t.Cleanup(func() { _ = store.Close() })
}

func (f *sharedTaskFixture) roomTasks() string {
	return filepath.Join(f.tasks, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
}

func legacyRoomTasksPath(root, tenantID, agentID, roomID string) string {
	return filepath.Join(root, "tenants", SharedTaskKey(tenantID), "agents", SharedTaskKey(agentID), "rooms", SharedTaskKey(roomID), "tasks")
}

func metaScope() *SharedTaskScope {
	return &SharedTaskScope{Version: 1, TenantID: "tenant-1", AgentID: "agent-1", OriginRoomID: "room-1", Role: "meta"}
}

func alterScope(taskID, roomID string) *SharedTaskScope {
	return &SharedTaskScope{Version: 1, TenantID: "tenant-1", AgentID: "agent-1", OriginRoomID: roomID, Role: "alter_ego", TaskID: taskID}
}

func scopedView(generation, key string, scope *SharedTaskScope) View {
	view := testView(generation)
	view.ExecutionContextKey = key
	view.SharedTaskScope = scope
	return view
}

func applyScoped(t *testing.T, store *ViewStore, view View) ViewRecord {
	t.Helper()
	record, err := store.applyTestView(context.Background(), view, "")
	if err != nil {
		t.Fatalf("apply %s: %v", view.ExecutionContextKey, err)
	}
	return record
}

func waitFor(t *testing.T, timeout time.Duration, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readsAs(path, content string) func() bool {
	return func() bool {
		data, err := os.ReadFile(path)
		return err == nil && string(data) == content
	}
}

func TestSharedTaskKeyHashesIdentity(t *testing.T) {
	// Node: createHash("sha256").update(value).digest("hex").slice(0, 48)
	for value, expected := range map[string]string{
		"tenant-1": "0a96abb33b07ff0e8f48bcc4893e0e7346bff899dd316979",
		"Größe":    "aedc3f80989a6546962705852b2f4a481dbd1e4907606935",
	} {
		if got := SharedTaskKey(value); got != expected {
			t.Fatalf("SharedTaskKey(%q) = %s, want %s", value, got, expected)
		}
	}
}

func TestSharedTaskLinksShareOneTaskBetweenTwoContexts(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	meta := applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, metaScope()))
	alter := applyScoped(t, fixture.store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))

	taskRoot := filepath.Join(fixture.roomTasks(), "task-1")
	info, err := os.Lstat(taskRoot)
	if err != nil || !realDirectory(info) {
		t.Fatalf("alter_ego Task directory: %v %v", info, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("Task directory mode = %v", info.Mode().Perm())
	}
	alterLink := filepath.Join(alter.WorkspacePath, "playground", "task-1")
	if target, err := os.Readlink(alterLink); err != nil || target != taskRoot {
		t.Fatalf("alter_ego link = %q %v", target, err)
	}
	if err := os.WriteFile(filepath.Join(alterLink, "report.md"), []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	metaReport := filepath.Join(meta.WorkspacePath, "playground", "task-1", "report.md")
	// The alter_ego activation kicks the Meta; the periodic check is a backstop.
	waitFor(t, time.Second, "Meta to read the alter_ego report", readsAs(metaReport, "first"))
	// A complete replacement on the same file system is visible on reopen.
	temporary := filepath.Join(alterLink, ".report.md.tmp")
	if err := os.WriteFile(temporary, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temporary, filepath.Join(alterLink, "report.md")); err != nil {
		t.Fatal(err)
	}
	if !readsAs(metaReport, "second")() {
		t.Fatal("Meta did not read the replaced report")
	}
	// Ordinary playground files stay private to each Context.
	if err := os.WriteFile(filepath.Join(alter.WorkspacePath, "playground", "scratch.txt"), []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(meta.WorkspacePath, "playground", "scratch.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary playground file leaked: %v", err)
	}
	access, err := fixture.store.SharedTaskAccess(context.Background(), testAlterKey, alter.View.ViewDigest)
	if err != nil || access.WritableTaskRoot != taskRoot || access.WritableTaskLink != filepath.Join("playground", "task-1") || access.ReadableTasksRoot != fixture.roomTasks() {
		t.Fatalf("alter_ego access = %+v %v", access, err)
	}
	access, err = fixture.store.SharedTaskAccess(context.Background(), testMetaKey, meta.View.ViewDigest)
	if err != nil || access.ReadableTasksRoot != fixture.roomTasks() || access.WritableTaskRoot != "" {
		t.Fatalf("Meta access = %+v %v", access, err)
	}
}

func TestAlterEgoReadsOtherTasksOfItsRoom(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	first := applyScoped(t, fixture.store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	if err := os.WriteFile(filepath.Join(first.WorkspacePath, "playground", "task-1", "image.png"), []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := applyScoped(t, fixture.store, scopedView("alter-2", `["alter_ego","agent-1","task-2"]`, alterScope("task-2", "room-1")))
	other := applyScoped(t, fixture.store, scopedView("alter-3", `["alter_ego","agent-1","task-3"]`, alterScope("task-3", "room-2")))

	// A later Task reads an earlier one at the path the earlier one reported.
	if !readsAs(filepath.Join(second.WorkspacePath, "playground", "task-1", "image.png"), "first")() {
		t.Fatal("the later Task cannot read the earlier Task's output")
	}
	// An earlier Task sees a later one without being applied again.
	if err := os.WriteFile(filepath.Join(second.WorkspacePath, "playground", "task-2", "notes.md"), []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !readsAs(filepath.Join(first.WorkspacePath, "playground", "task-2", "notes.md"), "second")() {
		t.Fatal("the earlier Task cannot read the later Task's output")
	}
	// Tasks of another Room stay out of reach both ways.
	for _, entry := range []string{
		filepath.Join(other.WorkspacePath, "playground", "task-1"),
		filepath.Join(first.WorkspacePath, "playground", "task-3"),
		filepath.Join(second.WorkspacePath, "playground", "task-3"),
	} {
		if _, err := os.Lstat(entry); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s crosses Rooms: %v", entry, err)
		}
	}
	access, err := fixture.store.SharedTaskAccess(context.Background(), `["alter_ego","agent-1","task-2"]`, second.View.ViewDigest)
	if err != nil || access.WritableTaskRoot != filepath.Join(fixture.roomTasks(), "task-2") || access.ReadableTasksRoot != fixture.roomTasks() {
		t.Fatalf("alter_ego access = %+v %v", access, err)
	}

	// A sibling entry the Agent occupied is reported, not fatal.
	fixture.reopen(t)
	occupied := filepath.Join(contextWorkspace(fixture.views, `["alter_ego","agent-1","task-4"]`), "playground", "task-1")
	if err := os.MkdirAll(filepath.Dir(occupied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(occupied, []byte("user"), 0o600); err != nil {
		t.Fatal(err)
	}
	fourth := applyScoped(t, fixture.store, scopedView("alter-4", `["alter_ego","agent-1","task-4"]`, alterScope("task-4", "room-1")))
	if !readsAs(occupied, "user")() || !readsAs(filepath.Join(fourth.WorkspacePath, "playground", "task-2", "notes.md"), "second")() {
		t.Fatal("a conflicting sibling entry blocked the other links")
	}
}

func TestMetaDiscoversConcurrentlyCreatedTasksWithinPollInterval(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	fixture.store.shared.poll = 200 * time.Millisecond
	meta := applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, metaScope()))
	// Tasks created by another daemon (a Worker on the same volume) arrive
	// without a local kick.
	var group sync.WaitGroup
	const count = 20
	for index := range count {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := os.Mkdir(filepath.Join(fixture.roomTasks(), fmt.Sprintf("task-%02d", index)), 0o700); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	for _, invalid := range []string{".hidden", "bad name"} {
		if err := os.Mkdir(filepath.Join(fixture.roomTasks(), invalid), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fixture.roomTasks(), "not-a-task"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	playground := filepath.Join(meta.WorkspacePath, "playground")
	waitFor(t, 2*time.Second, "every concurrent Task link", func() bool {
		for index := range count {
			if _, err := os.Stat(filepath.Join(playground, fmt.Sprintf("task-%02d", index))); err != nil {
				return false
			}
		}
		return true
	})
	for _, name := range []string{".hidden", "bad name", "not-a-task"} {
		if _, err := os.Lstat(filepath.Join(playground, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q was linked: %v", name, err)
		}
	}
	for index := range count {
		name := fmt.Sprintf("task-%02d", index)
		if target, err := os.Readlink(filepath.Join(playground, name)); err != nil || target != filepath.Join(fixture.roomTasks(), name) {
			t.Fatalf("%s link = %q %v", name, target, err)
		}
	}
}

func TestSharedTaskLinksAndDiscoveryRestoreAfterRestart(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	meta := applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, metaScope()))
	alter := applyScoped(t, fixture.store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	if err := os.WriteFile(filepath.Join(alter.WorkspacePath, "playground", "task-1", "report.md"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, "Meta link", readsAs(filepath.Join(meta.WorkspacePath, "playground", "task-1", "report.md"), "kept"))
	if err := fixture.store.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.reopen(t)
	if err := os.Mkdir(filepath.Join(fixture.roomTasks(), "task-2"), 0o700); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, "restored Meta discovery", func() bool {
		_, err := os.Stat(filepath.Join(meta.WorkspacePath, "playground", "task-2"))
		return err == nil
	})
	if !readsAs(filepath.Join(meta.WorkspacePath, "playground", "task-1", "report.md"), "kept")() {
		t.Fatal("Meta lost the Task link across restart")
	}
	// A newer View with the same scope reuses the registered link.
	restored := scopedView("alter-2", testAlterKey, alterScope("task-1", "room-1"))
	record := applyScoped(t, fixture.store, restored)
	if !readsAs(filepath.Join(record.WorkspacePath, "playground", "task-1", "report.md"), "kept")() {
		t.Fatal("restored alter_ego lost its Task")
	}
}

func TestSharedTaskScopeMustMatchContextAndRegistration(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	store := fixture.store
	for name, command := range map[string]View{
		"meta on alter_ego key":  scopedView("bad", testAlterKey, metaScope()),
		"other task":             scopedView("bad", testAlterKey, alterScope("task-2", "room-1")),
		"other room meta":        scopedView("bad", `["meta","agent-1","room","room-2"]`, metaScope()),
		"cross-room meta key":    scopedView("bad", `["meta","agent-1"]`, metaScope()),
		"meta with task":         scopedView("bad", testMetaKey, &SharedTaskScope{Version: 1, TenantID: "tenant-1", AgentID: "agent-1", OriginRoomID: "room-1", Role: "meta", TaskID: "task-1"}),
		"other tenant":           scopedView("bad", testAlterKey, &SharedTaskScope{Version: 1, TenantID: "tenant-2", AgentID: "agent-1", OriginRoomID: "room-1", Role: "alter_ego", TaskID: "task-1"}),
		"other agent":            scopedView("bad", `["alter_ego","agent-2","task-1"]`, &SharedTaskScope{Version: 1, TenantID: "tenant-1", AgentID: "agent-2", OriginRoomID: "room-1", Role: "alter_ego", TaskID: "task-1"}),
		"version 2":              scopedView("bad", testAlterKey, &SharedTaskScope{Version: 2, TenantID: "tenant-1", AgentID: "agent-1", OriginRoomID: "room-1", Role: "alter_ego", TaskID: "task-1"}),
		"path segment task":      scopedView("bad", `["alter_ego","agent-1",".."]`, alterScope("..", "room-1")),
		"read-only playground":   withMapping(scopedView("bad", testAlterKey, alterScope("task-1", "room-1")), "playground", "read_only"),
		"read-only parent above": withMapping(scopedView("bad", testAlterKey, alterScope("task-1", "room-1")), "playground/task-1/x", "read_only"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := store.applyTestView(context.Background(), command, ""); err == nil {
				t.Fatal("invalid scope accepted")
			}
		})
	}
	if _, err := os.Stat(fixture.tasks); err == nil {
		if entries, _ := os.ReadDir(fixture.tasks); len(entries) != 0 {
			t.Fatalf("an invalid scope created shared directories: %v", entries)
		}
	}

	applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	refresh := scopedView("alter-2", testAlterKey, alterScope("task-1", "room-2"))
	if _, err := store.applyTestView(context.Background(), refresh, ""); !errors.Is(err, ErrSharedTaskScopeConflict) {
		t.Fatalf("refresh with another origin = %v", err)
	}
	refresh.SharedTaskScope = nil
	if _, err := store.applyTestView(context.Background(), refresh, ""); !errors.Is(err, ErrSharedTaskScopeConflict) {
		t.Fatalf("refresh without the scope = %v", err)
	}
	refresh.SharedTaskScope = alterScope("task-1", "room-1")
	refreshed := applyScoped(t, store, refresh)
	moved := scopedView("alter-3", testAlterKey, alterScope("task-1", "room-2"))
	if _, err := store.applyTestView(context.Background(), moved, ""); !errors.Is(err, ErrSharedTaskScopeConflict) {
		t.Fatalf("restore with another origin = %v", err)
	}
	for _, candidate := range []string{
		filepath.Join(fixture.tasks, SharedTaskRoomKey("tenant-1", "agent-1", "room-2")),
		filepath.Join(fixture.tasks, "tenants", SharedTaskKey("tenant-1"), "agents", SharedTaskKey("agent-1"), "rooms", SharedTaskKey("room-2")),
	} {
		if _, err := os.Stat(candidate); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused scope created the other origin %s: %v", candidate, err)
		}
	}
	moved.SharedTaskScope = nil
	if _, err := store.applyTestView(context.Background(), moved, ""); !errors.Is(err, ErrSharedTaskScopeConflict) {
		t.Fatalf("restore without the registered scope = %v", err)
	}
	if target, err := os.Readlink(filepath.Join(refreshed.WorkspacePath, "playground", "task-1")); err != nil || target != filepath.Join(fixture.roomTasks(), "task-1") {
		t.Fatalf("refused restore changed the link: %q %v", target, err)
	}
}

func withMapping(view View, target, access string) View {
	view.Mappings = []Mapping{{Kind: "memory", TargetPath: target, Access: access}}
	return view
}

func TestAlterEgoAdoptsItsPreUpgradeTaskDirectory(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	legacy := filepath.Join(contextWorkspace(fixture.views, testAlterKey), "playground", "task-1")
	if err := os.MkdirAll(filepath.Join(legacy, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"report.md": "draft", "notes/a.txt": "a"} {
		if err := os.WriteFile(filepath.Join(legacy, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	alter := applyScoped(t, fixture.store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	taskRoot := filepath.Join(fixture.roomTasks(), "task-1")
	link := filepath.Join(alter.WorkspacePath, "playground", "task-1")
	if info, err := os.Lstat(link); err != nil || !directoryLink(info) {
		t.Fatalf("Task entry after adoption = %v %v", info, err)
	}
	for name, content := range map[string]string{"report.md": "draft", "notes/a.txt": "a"} {
		if !readsAs(filepath.Join(taskRoot, name), content)() || !readsAs(filepath.Join(link, name), content)() {
			t.Fatalf("%s was not adopted", name)
		}
	}
}

func TestAlterEgoNeverAdoptsOverSharedTaskFiles(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	taskRoot := filepath.Join(fixture.roomTasks(), "task-1")
	if err := os.MkdirAll(taskRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskRoot, "report.md"), []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(contextWorkspace(fixture.views, testAlterKey), "playground", "task-1")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "report.md"), []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.applyTestView(context.Background(), scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")), ""); !errors.Is(err, ErrSharedTaskPathConflict) {
		t.Fatalf("adoption over a shared file = %v", err)
	}
	if !readsAs(filepath.Join(taskRoot, "report.md"), "shared")() || !readsAs(filepath.Join(legacy, "report.md"), "legacy")() {
		t.Fatal("a refused adoption changed either file")
	}
}

func TestRefreshAddsScopeToAViewPublishedBeforeSharedTasks(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	if err := os.MkdirAll(filepath.Join(fixture.roomTasks(), "task-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, nil))
	refreshed := applyScoped(t, fixture.store, scopedView("meta-2", testMetaKey, metaScope()))
	if info, err := os.Lstat(filepath.Join(refreshed.WorkspacePath, "playground", "task-1")); err != nil || !directoryLink(info) {
		t.Fatalf("refreshed Meta entry = %v %v", info, err)
	}
	unscoped := scopedView("meta-3", testMetaKey, nil)
	if _, err := fixture.store.applyTestView(context.Background(), unscoped, ""); !errors.Is(err, ErrSharedTaskScopeConflict) {
		t.Fatalf("refresh that drops the scope = %v", err)
	}
}

func TestSharedTaskEntryOccupiedByUserContentIsAConflict(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	occupied := filepath.Join(contextWorkspace(fixture.views, testAlterKey), "playground", "task-1")
	if err := os.MkdirAll(filepath.Dir(occupied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(occupied, []byte("user"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.applyTestView(context.Background(), scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")), ""); !errors.Is(err, ErrSharedTaskPathConflict) {
		t.Fatalf("occupied alter_ego entry = %v", err)
	}
	if !readsAs(occupied, "user")() {
		t.Fatal("user content was overwritten")
	}

	meta := applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, metaScope()))
	userEntry := filepath.Join(meta.WorkspacePath, "playground", "task-2")
	if err := os.WriteFile(userEntry, []byte("user file"), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	foreignLink := filepath.Join(meta.WorkspacePath, "playground", "task-4")
	if err := workspace.CreateDirectoryLink(foreign, foreignLink); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"task-2", "task-3", "task-4"} {
		if err := os.Mkdir(filepath.Join(fixture.roomTasks(), name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 2*time.Second, "the unoccupied Task link", func() bool {
		_, err := os.Stat(filepath.Join(meta.WorkspacePath, "playground", "task-3"))
		return err == nil
	})
	if !readsAs(userEntry, "user file")() {
		t.Fatal("Meta replaced a user file")
	}
	if target, err := os.Readlink(foreignLink); err != nil || target != foreign {
		t.Fatalf("Meta replaced an unknown link: %q %v", target, err)
	}
}

func TestMetaDiscoveryKeepsLinksWhileTasksDirectoryIsUnreadable(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	meta := applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, metaScope()))
	if err := os.Mkdir(filepath.Join(fixture.roomTasks(), "task-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(meta.WorkspacePath, "playground", "task-1")
	waitFor(t, time.Second, "first link", func() bool { _, err := os.Lstat(link); return err == nil })
	// The storage disappears: listing fails, which must not read as empty.
	hidden := fixture.roomTasks() + ".unavailable"
	if err := os.Rename(fixture.roomTasks(), hidden); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * fixture.store.shared.poll)
	if info, err := os.Lstat(link); err != nil || !directoryLink(info) {
		t.Fatalf("an unreadable tasks directory removed a link: %v", err)
	}
	if err := os.Rename(hidden, fixture.roomTasks()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(fixture.roomTasks(), "task-2"), 0o700); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, "discovery after recovery", func() bool {
		_, err := os.Stat(filepath.Join(meta.WorkspacePath, "playground", "task-2"))
		return err == nil
	})
}

func TestMetaDiscoveryRestoresARemovedTaskLink(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	meta := applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, metaScope()))
	if err := os.Mkdir(filepath.Join(fixture.roomTasks(), "task-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(meta.WorkspacePath, "playground", "task-1")
	waitFor(t, time.Second, "first link", func() bool { _, err := os.Lstat(link); return err == nil })
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, "restored link", func() bool {
		info, err := os.Lstat(link)
		return err == nil && directoryLink(info)
	})

	// A crash inside a Windows junction creation leaves an empty directory.
	// Discovery may relink between the two steps, so retry until the
	// directory takes the place.
	for attempt := 0; ; attempt++ {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		err := os.Mkdir(link, 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || attempt == 10 {
			t.Fatal(err)
		}
	}
	waitFor(t, 2*time.Second, "link over a half-created junction", func() bool {
		info, err := os.Lstat(link)
		return err == nil && directoryLink(info)
	})
}

func TestForgottenAgentAndGenerationCleanupKeepSharedTaskFiles(t *testing.T) {
	fixture := openSharedTaskFixture(t)
	applyScoped(t, fixture.store, scopedView("meta-1", testMetaKey, metaScope()))
	alter := applyScoped(t, fixture.store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	report := filepath.Join(fixture.roomTasks(), "task-1", "report.md")
	if err := os.WriteFile(report, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.store.ForgetAgent("tenant-1", "agent-1")
	if !readsAs(report, "kept")() || !readsAs(filepath.Join(alter.WorkspacePath, "playground", "task-1", "report.md"), "kept")() {
		t.Fatal("forgetting the Agent removed shared Task files or links")
	}
	fixture.store.shared.mu.Lock()
	loops := len(fixture.store.shared.loops)
	fixture.store.shared.mu.Unlock()
	if loops != 0 {
		t.Fatalf("a forgotten Agent's Meta still has %d discovery loops", loops)
	}

	generation := filepath.Join(t.TempDir(), ".generation-1")
	if err := os.MkdirAll(generation, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := workspace.CreateDirectoryLink(filepath.Dir(report), filepath.Join(generation, "task-1")); err != nil {
		t.Fatal(err)
	}
	if err := removeGeneration(generation); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(report)
	if err != nil || !readsAs(report, "kept")() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("generation cleanup touched the Task: %v %v", info, err)
	}
}

func TestSharedTaskScopeNeedsConfiguredStorage(t *testing.T) {
	store, err := OpenViewStore(filepath.Join(t.TempDir(), "views.sqlite"), filepath.Join(t.TempDir(), "views"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	command := scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1"))
	if _, err := store.applyTestView(context.Background(), command, ""); !errors.Is(err, ErrSharedTaskStorageUnavailable) {
		t.Fatalf("scope without storage = %v", err)
	}
}

func TestSharedTaskRoomKeyHashesCompositeIdentity(t *testing.T) {
	got := SharedTaskRoomKey("tenant-1", "agent-1", "room-1")
	sum := sha256.Sum256([]byte("tenant-1\x00agent-1\x00room-1"))
	want := hex.EncodeToString(sum[:])[:32]
	if got != want {
		t.Fatalf("SharedTaskRoomKey = %q, want %q", got, want)
	}
	if len(got) != 32 || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(got) {
		t.Fatalf("SharedTaskRoomKey format = %q", got)
	}
	if again := SharedTaskRoomKey("tenant-1", "agent-1", "room-1"); again != got {
		t.Fatalf("SharedTaskRoomKey not deterministic: %q != %q", again, got)
	}

	keys := map[string]string{
		`("a","b","c")`: SharedTaskRoomKey("a", "b", "c"),
		`("ab","","c")`: SharedTaskRoomKey("ab", "", "c"),
		`("a","bc","")`: SharedTaskRoomKey("a", "bc", ""),
		`("","ab","c")`: SharedTaskRoomKey("", "ab", "c"),
	}
	seen := make(map[string]string, len(keys))
	for label, key := range keys {
		if other, duplicate := seen[key]; duplicate {
			t.Fatalf("SharedTaskRoomKey collision between %s and %s: %s", label, other, key)
		}
		seen[key] = label
	}
}

func TestSharedTaskCompactPathStaysWellBelowWindowsMaxPath(t *testing.T) {
	const (
		stateDir = `C:\Users\Administrator\AppData\Local\Linger\Computer\state`
		tenantID = "11111111-2222-3333-4444-555555555555"
		agentID  = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		roomID   = "99999999-8888-7777-6666-555555555555"
		taskID   = "123e4567-e89b-12d3-a456-426614174000"
	)
	compactPath := stateDir + `\t\` + SharedTaskRoomKey(tenantID, agentID, roomID) + `\` + taskID
	legacyPath := stateDir + `\task-workspaces\tenants\` + SharedTaskKey(tenantID) + `\agents\` + SharedTaskKey(agentID) + `\rooms\` + SharedTaskKey(roomID) + `\tasks\` + taskID
	if len(compactPath) >= 160 {
		t.Fatalf("compact Windows path length = %d (%s), want < 160", len(compactPath), compactPath)
	}
	if savings := len(legacyPath) - len(compactPath); savings < 150 {
		t.Fatalf("path savings = %d (legacy=%d compact=%d), want >= 150", savings, len(legacyPath), len(compactPath))
	}
}

func TestLegacyRoomCompatibilityWithLegacyRoot(t *testing.T) {
	state := t.TempDir()
	compactRoot := filepath.Join(state, "t")
	legacyRoot := filepath.Join(state, "task-workspaces")
	legacyRoom1 := legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1")
	legacyTask1 := filepath.Join(legacyRoom1, "task-1")
	if err := os.MkdirAll(legacyTask1, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyTask1, "existing.txt"), []byte("from-legacy"), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.shared.poll = 50 * time.Millisecond
	if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
		t.Fatal(err)
	}

	meta1 := applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
	alter1 := applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	alter2 := applyScoped(t, store, scopedView("alter-2", `["alter_ego","agent-1","task-2"]`, alterScope("task-2", "room-1")))

	legacyTask2 := filepath.Join(legacyRoom1, "task-2")
	if err := os.WriteFile(filepath.Join(alter2.WorkspacePath, "playground", "task-2", "sibling.txt"), []byte("new-sibling"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Both tasks and the Meta stay pinned to the legacy Room directory with no compact split.
	compactRoom1 := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
	if _, err := os.Lstat(compactRoom1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy Room unexpectedly created compact directory %s: %v", compactRoom1, err)
	}
	waitFor(t, time.Second, "Meta reads both legacy tasks", func() bool {
		return readsAs(filepath.Join(meta1.WorkspacePath, "playground", "task-1", "existing.txt"), "from-legacy")() &&
			readsAs(filepath.Join(meta1.WorkspacePath, "playground", "task-2", "sibling.txt"), "new-sibling")()
	})
	if target, err := os.Readlink(filepath.Join(alter1.WorkspacePath, "playground", "task-1")); err != nil || target != legacyTask1 {
		t.Fatalf("alter1 link = %q %v, want %q", target, err, legacyTask1)
	}
	if target, err := os.Readlink(filepath.Join(alter2.WorkspacePath, "playground", "task-2")); err != nil || target != legacyTask2 {
		t.Fatalf("alter2 link = %q %v, want %q", target, err, legacyTask2)
	}
	if !readsAs(filepath.Join(alter1.WorkspacePath, "playground", "task-2", "sibling.txt"), "new-sibling")() {
		t.Fatal("existing legacy task did not see new sibling task")
	}
	if !readsAs(filepath.Join(alter2.WorkspacePath, "playground", "task-1", "existing.txt"), "from-legacy")() {
		t.Fatal("new sibling task did not see existing legacy task")
	}

	metaAccess, err := store.SharedTaskAccess(t.Context(), testMetaKey, meta1.View.ViewDigest)
	if err != nil || metaAccess.ReadableTasksRoot != legacyRoom1 || metaAccess.WritableTaskRoot != "" {
		t.Fatalf("legacy Meta access = %+v %v", metaAccess, err)
	}
	alter2Access, err := store.SharedTaskAccess(t.Context(), `["alter_ego","agent-1","task-2"]`, alter2.View.ViewDigest)
	if err != nil || alter2Access.ReadableTasksRoot != legacyRoom1 || alter2Access.WritableTaskRoot != legacyTask2 {
		t.Fatalf("legacy alter2 access = %+v %v", alter2Access, err)
	}

	// Live playground reads both legacy tasks cleanly.
	for taskID, want := range map[string][2]string{
		"task-1": {"existing.txt", "from-legacy"},
		"task-2": {"sibling.txt", "new-sibling"},
	} {
		folder := PlaygroundFolder{TaskID: taskID, OriginRoomID: "room-1"}
		listed, err := store.ListPlayground(t.Context(), "tenant-1", "agent-1", folder, "")
		if err != nil {
			t.Fatalf("ListPlayground(%s): %v", taskID, err)
		}
		files := listed["files"].([]map[string]any)
		if len(files) != 1 || files[0]["name"] != want[0] {
			t.Fatalf("ListPlayground(%s) = %v", taskID, listed)
		}
		if got := string(readWholePlaygroundFile(t, store, folder, want[0])); got != want[1] {
			t.Fatalf("ReadPlayground(%s/%s) = %q, want %q", taskID, want[0], got, want[1])
		}
	}

	// A brand-new Room in the same store uses the compact layout.
	room2MetaScope := &SharedTaskScope{Version: 1, TenantID: "tenant-1", AgentID: "agent-1", OriginRoomID: "room-2", Role: "meta"}
	meta2 := applyScoped(t, store, scopedView("meta-2", `["meta","agent-1","room","room-2"]`, room2MetaScope))
	alter3 := applyScoped(t, store, scopedView("alter-3", `["alter_ego","agent-1","task-3"]`, alterScope("task-3", "room-2")))
	compactRoom2 := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-2"))
	compactTask3 := filepath.Join(compactRoom2, "task-3")
	if err := os.WriteFile(filepath.Join(alter3.WorkspacePath, "playground", "task-3", "compact.txt"), []byte("in-compact"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-2")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new Room unexpectedly created legacy directory: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(alter3.WorkspacePath, "playground", "task-3")); err != nil || target != compactTask3 {
		t.Fatalf("alter3 link = %q %v, want %q", target, err, compactTask3)
	}
	waitFor(t, time.Second, "new Room Meta reads compact task", readsAs(filepath.Join(meta2.WorkspacePath, "playground", "task-3", "compact.txt"), "in-compact"))
	alter3Access, err := store.SharedTaskAccess(t.Context(), `["alter_ego","agent-1","task-3"]`, alter3.View.ViewDigest)
	if err != nil || alter3Access.ReadableTasksRoot != compactRoom2 || alter3Access.WritableTaskRoot != compactTask3 {
		t.Fatalf("compact alter3 access = %+v %v", alter3Access, err)
	}
	room2Folder := PlaygroundFolder{TaskID: "task-3", OriginRoomID: "room-2"}
	if got := string(readWholePlaygroundFile(t, store, room2Folder, "compact.txt")); got != "in-compact" {
		t.Fatalf("ReadPlayground(room-2/task-3) = %q, want %q", got, "in-compact")
	}
}

func TestTransientlyMissingLegacyRoomStaysPinnedViaSQLite(t *testing.T) {
	state := t.TempDir()
	compactRoot := filepath.Join(state, "t")
	legacyRoot := filepath.Join(state, "task-workspaces")
	legacyRoom := legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1")
	if err := os.MkdirAll(filepath.Join(legacyRoom, "task-1"), 0o700); err != nil {
		t.Fatal(err)
	}

	store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.shared.poll = 50 * time.Millisecond
	if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
		t.Fatal(err)
	}

	meta := applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
	link1 := filepath.Join(meta.WorkspacePath, "playground", "task-1")
	waitFor(t, time.Second, "legacy task-1 link", func() bool {
		target, err := os.Readlink(link1)
		return err == nil && target == filepath.Join(legacyRoom, "task-1")
	})

	cached := metaDiscoveryProgress{reported: map[string]bool{}}
	if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &cached) || cached.failing || cached.baseRoot != legacyRoot {
		t.Fatalf("initial cached discovery = %+v, want legacyRoot %q without failure", cached, legacyRoot)
	}

	// Hide the legacy Room tasks directory; SQLite registered links keep the Room pinned to legacy.
	hidden := legacyRoom + ".unavailable"
	if err := os.Rename(legacyRoom, hidden); err != nil {
		t.Fatal(err)
	}

	if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &cached) || !cached.failing || cached.baseRoot != "" || !cached.verified.IsZero() {
		t.Fatalf("cached discovery while legacy hidden = %+v, want failing with cleared cache", cached)
	}
	fresh := metaDiscoveryProgress{reported: map[string]bool{}}
	if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &fresh) || !fresh.failing {
		t.Fatalf("fresh discovery while legacy hidden = %+v, want failing", fresh)
	}

	if info, err := os.Lstat(link1); err != nil || !directoryLink(info) {
		t.Fatalf("transiently missing legacy directory removed task-1 link: %v", err)
	}
	compactRoom := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
	if _, err := os.Lstat(compactRoom); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("transiently missing legacy directory fell back to compact layout: %v", err)
	}
	access, err := store.SharedTaskAccess(t.Context(), testMetaKey, meta.View.ViewDigest)
	if err != nil || access.ReadableTasksRoot != legacyRoom {
		t.Fatalf("SharedTaskAccess while legacy directory hidden = %+v %v, want %q", access, err, legacyRoom)
	}

	// Restore the legacy directory and add task-2; discovery resumes under legacy.
	if err := os.Rename(hidden, legacyRoom); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(legacyRoom, "task-2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &cached) || cached.failing || cached.baseRoot != legacyRoot {
		t.Fatalf("discovery after legacy recovery = %+v, want recovered on %q", cached, legacyRoot)
	}
	link2 := filepath.Join(meta.WorkspacePath, "playground", "task-2")
	if target, err := os.Readlink(link2); err != nil || target != filepath.Join(legacyRoom, "task-2") {
		t.Fatalf("legacy task-2 link after recovery = %q %v, want %q", target, err, filepath.Join(legacyRoom, "task-2"))
	}
	if _, err := os.Lstat(compactRoom); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovered legacy Room created compact directory: %v", err)
	}

	// Verify platform path matching semantics directly.
	if !sameSharedTaskPathForOS(`C:\Users\Alice\tasks`, `c:\users\alice\tasks`, "windows") {
		t.Fatal("expected case-insensitive path match on windows")
	}
	if sameSharedTaskPathForOS("/tmp/Alice/tasks", "/tmp/alice/tasks", "linux") {
		t.Fatal("expected case-sensitive path match on linux")
	}
}

func TestSingleRootLegacyRoomDetection(t *testing.T) {
	root := t.TempDir()
	sharedRoot := filepath.Join(root, "shared")
	legacyRoom := legacyRoomTasksPath(sharedRoot, "tenant-1", "agent-1", "room-1")
	if err := os.MkdirAll(filepath.Join(legacyRoom, "task-1"), 0o700); err != nil {
		t.Fatal(err)
	}

	store, err := OpenViewStore(filepath.Join(root, "context-views.sqlite"), filepath.Join(root, "context-views"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.shared.poll = 50 * time.Millisecond
	if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(sharedRoot)); err != nil {
		t.Fatal(err)
	}

	applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
	alter2 := applyScoped(t, store, scopedView("alter-2", `["alter_ego","agent-1","task-2"]`, alterScope("task-2", "room-1")))
	if target, err := os.Readlink(filepath.Join(alter2.WorkspacePath, "playground", "task-2")); err != nil || target != filepath.Join(legacyRoom, "task-2") {
		t.Fatalf("single-root legacy Room task-2 link = %q %v, want %q", target, err, filepath.Join(legacyRoom, "task-2"))
	}
	if _, err := os.Lstat(filepath.Join(sharedRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("single-root legacy Room created compact directory: %v", err)
	}

	// A new Room without a legacy directory uses the compact layout under sharedRoot.
	alter3 := applyScoped(t, store, scopedView("alter-3", `["alter_ego","agent-1","task-3"]`, alterScope("task-3", "room-2")))
	wantCompact := filepath.Join(sharedRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-2"), "task-3")
	if target, err := os.Readlink(filepath.Join(alter3.WorkspacePath, "playground", "task-3")); err != nil || target != wantCompact {
		t.Fatalf("single-root new Room task-3 link = %q %v, want %q", target, err, wantCompact)
	}
}

func TestSharedTaskPathConflictAtLegacyOrCompactRoomPath(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, compactRoot, legacyRoot string)
	}{
		{
			name: "file_at_legacy_room_path",
			setup: func(t *testing.T, _, legacyRoot string) {
				legacyRoom := legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1")
				if err := os.MkdirAll(filepath.Dir(legacyRoom), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(legacyRoom, []byte("not-a-dir"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlink_at_legacy_room_path",
			setup: func(t *testing.T, _, legacyRoot string) {
				legacyRoom := legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1")
				if err := os.MkdirAll(filepath.Dir(legacyRoom), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := createTestDirectoryLink(t.TempDir(), legacyRoom); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "file_at_legacy_intermediate_path",
			setup: func(t *testing.T, _, legacyRoot string) {
				intermediate := filepath.Dir(legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1"))
				if err := os.MkdirAll(filepath.Dir(intermediate), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(intermediate, []byte("not-a-dir"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlink_at_legacy_intermediate_path",
			setup: func(t *testing.T, _, legacyRoot string) {
				intermediate := filepath.Dir(legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1"))
				if err := os.MkdirAll(filepath.Dir(intermediate), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := createTestDirectoryLink(t.TempDir(), intermediate); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "file_at_compact_room_path",
			setup: func(t *testing.T, compactRoot, _ string) {
				compactRoom := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
				if err := os.MkdirAll(filepath.Dir(compactRoom), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(compactRoom, []byte("not-a-dir"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlink_at_compact_room_path",
			setup: func(t *testing.T, compactRoot, _ string) {
				compactRoom := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
				if err := os.MkdirAll(filepath.Dir(compactRoom), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := createTestDirectoryLink(t.TempDir(), compactRoom); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			compactRoot := filepath.Join(state, "t")
			legacyRoot := filepath.Join(state, "task-workspaces")
			tc.setup(t, compactRoot, legacyRoot)

			store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
				t.Fatal(err)
			}

			if _, err := store.applyTestView(t.Context(), scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")), ""); !errors.Is(err, ErrSharedTaskPathConflict) {
				t.Fatalf("apply with conflicting room path = %v, want ErrSharedTaskPathConflict", err)
			}
		})
	}
}

func TestResolveSharedTaskRoomFailsClosedOnContextStoreOrSQLiteError(t *testing.T) {
	setupHiddenLegacy := func(t *testing.T) (*ViewStore, ViewRecord, string) {
		t.Helper()
		state := t.TempDir()
		compactRoot := filepath.Join(state, "t")
		legacyRoot := filepath.Join(state, "task-workspaces")
		legacyRoom := legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1")
		if err := os.MkdirAll(filepath.Join(legacyRoom, "task-1"), 0o700); err != nil {
			t.Fatal(err)
		}
		store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
			t.Fatal(err)
		}
		alter := applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
		if err := os.Rename(legacyRoom, legacyRoom+".unavailable"); err != nil {
			t.Fatal(err)
		}
		compactRoom := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
		return store, alter, compactRoom
	}

	t.Run("canceled_context", func(t *testing.T) {
		store, alter, compactRoom := setupHiddenLegacy(t)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()

		store.mu.Lock()
		_, err := store.prepareSharedTask(canceled, *alterScope("task-2", "room-1"))
		store.mu.Unlock()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("prepareSharedTask(canceled) = %v, want context.Canceled", err)
		}
		if _, err := store.SharedTaskAccess(canceled, testAlterKey, alter.View.ViewDigest); !errors.Is(err, context.Canceled) {
			t.Fatalf("SharedTaskAccess(canceled) = %v, want context.Canceled", err)
		}
		if _, err := os.Lstat(compactRoom); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("canceled context created compact directory %s: %v", compactRoom, err)
		}
	})

	t.Run("closed_store", func(t *testing.T) {
		store, alter, compactRoom := setupHiddenLegacy(t)
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		store.mu.Lock()
		_, err := store.prepareSharedTask(t.Context(), *alterScope("task-2", "room-1"))
		store.mu.Unlock()
		if !errors.Is(err, ErrContextClosed) {
			t.Fatalf("prepareSharedTask(closed) = %v, want ErrContextClosed", err)
		}
		if _, err := store.SharedTaskAccess(t.Context(), testAlterKey, alter.View.ViewDigest); !errors.Is(err, ErrContextClosed) {
			t.Fatalf("SharedTaskAccess(closed) = %v, want ErrContextClosed", err)
		}
		if _, err := os.Lstat(compactRoom); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("closed store created compact directory %s: %v", compactRoom, err)
		}
	})

	t.Run("sqlite_error", func(t *testing.T) {
		store, alter, compactRoom := setupHiddenLegacy(t)
		if _, err := store.db.Exec(`DROP TABLE shared_task_links`); err != nil {
			t.Fatal(err)
		}

		if _, err := store.SharedTaskAccess(t.Context(), testAlterKey, alter.View.ViewDigest); err == nil {
			t.Fatal("SharedTaskAccess succeeded despite SQLite query error")
		}
		if _, err := store.applyTestView(t.Context(), scopedView("alter-2", `["alter_ego","agent-1","task-2"]`, alterScope("task-2", "room-1")), ""); err == nil {
			t.Fatal("applyTestView succeeded despite SQLite query error")
		}
		if _, err := os.Lstat(compactRoom); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("SQLite error created compact directory %s: %v", compactRoom, err)
		}
	})
}

func TestPlantedLegacySymlinkCannotHijackActiveCompactRoom(t *testing.T) {
	state := t.TempDir()
	compactRoot := filepath.Join(state, "t")
	legacyRoot := filepath.Join(state, "task-workspaces")

	store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.shared.poll = 50 * time.Millisecond
	if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
		t.Fatal(err)
	}

	// Linked active compact Room (room-1) and 0-task Meta-only compact Room (room-2).
	meta1 := applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
	alter1 := applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	room2MetaScope := &SharedTaskScope{Version: 1, TenantID: "tenant-1", AgentID: "agent-1", OriginRoomID: "room-2", Role: "meta"}
	meta2 := applyScoped(t, store, scopedView("meta-2", `["meta","agent-1","room","room-2"]`, room2MetaScope))

	decoyRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(decoyRoot, "decoy-task"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, roomID := range []string{"room-1", "room-2"} {
		legacyRoom := legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", roomID)
		if err := os.MkdirAll(filepath.Dir(legacyRoom), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := createTestDirectoryLink(decoyRoot, legacyRoom); err != nil {
			t.Fatal(err)
		}
	}

	compactRoom1 := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
	compactRoom2 := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-2"))

	// Both Rooms stay on compact in SharedTaskAccess despite planted legacy symlinks.
	if access, err := store.SharedTaskAccess(t.Context(), testMetaKey, meta1.View.ViewDigest); err != nil || access.ReadableTasksRoot != compactRoom1 {
		t.Fatalf("room-1 Meta access = %+v %v, want %q", access, err, compactRoom1)
	}
	if access, err := store.SharedTaskAccess(t.Context(), testAlterKey, alter1.View.ViewDigest); err != nil || access.WritableTaskRoot != filepath.Join(compactRoom1, "task-1") {
		t.Fatalf("room-1 alter1 access = %+v %v", access, err)
	}
	if access, err := store.SharedTaskAccess(t.Context(), `["meta","agent-1","room","room-2"]`, meta2.View.ViewDigest); err != nil || access.ReadableTasksRoot != compactRoom2 {
		t.Fatalf("room-2 Meta access = %+v %v, want %q", access, err, compactRoom2)
	}

	// Discovery ignores the decoy and links tasks created in each compact Room.
	if err := os.Mkdir(filepath.Join(compactRoom1, "task-2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(compactRoom2, "task-4"), 0o700); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, "room-1 compact task-2 link", func() bool {
		target, err := os.Readlink(filepath.Join(meta1.WorkspacePath, "playground", "task-2"))
		return err == nil && target == filepath.Join(compactRoom1, "task-2")
	})
	waitFor(t, 2*time.Second, "room-2 compact task-4 link", func() bool {
		target, err := os.Readlink(filepath.Join(meta2.WorkspacePath, "playground", "task-4"))
		return err == nil && target == filepath.Join(compactRoom2, "task-4")
	})
	// Exercise fresh (uncached) discovery resolution as well.
	freshRoom1 := metaDiscoveryProgress{reported: map[string]bool{}}
	if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &freshRoom1) || freshRoom1.failing || freshRoom1.baseRoot != compactRoot {
		t.Fatalf("fresh room-1 discovery = %+v, want compactRoot %q", freshRoom1, compactRoot)
	}
	freshRoom2 := metaDiscoveryProgress{reported: map[string]bool{}}
	if !store.discoverMetaTasks(t.Context(), `["meta","agent-1","room","room-2"]`, *room2MetaScope, &freshRoom2) || freshRoom2.failing || freshRoom2.baseRoot != compactRoot {
		t.Fatalf("fresh room-2 discovery = %+v, want compactRoot %q", freshRoom2, compactRoot)
	}
	for _, workspacePath := range []string{meta1.WorkspacePath, meta2.WorkspacePath} {
		if _, err := os.Lstat(filepath.Join(workspacePath, "playground", "decoy-task")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("planted legacy symlink hijacked discovery into %s: %v", workspacePath, err)
		}
	}

	// Sibling linking stays on compact as well.
	applyScoped(t, store, scopedView("alter-3", `["alter_ego","agent-1","task-3"]`, alterScope("task-3", "room-1")))
	if target, err := os.Readlink(filepath.Join(alter1.WorkspacePath, "playground", "task-3")); err != nil || target != filepath.Join(compactRoom1, "task-3") {
		t.Fatalf("sibling task-3 link = %q %v, want %q", target, err, filepath.Join(compactRoom1, "task-3"))
	}
}

func TestActiveRoomReplacedBySymlinkRejectedAcrossConsumers(t *testing.T) {
	t.Run("room_dir_replaced_by_symlink", func(t *testing.T) {
		state := t.TempDir()
		compactRoot := filepath.Join(state, "t")
		legacyRoot := filepath.Join(state, "task-workspaces")
		store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		store.shared.poll = 50 * time.Millisecond
		if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
			t.Fatal(err)
		}

		meta := applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
		alter := applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
		waitFor(t, time.Second, "initial Meta task-1 link", func() bool {
			_, err := os.Lstat(filepath.Join(meta.WorkspacePath, "playground", "task-1"))
			return err == nil
		})
		cached := metaDiscoveryProgress{reported: map[string]bool{}}
		if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &cached) || cached.failing || cached.baseRoot != compactRoot {
			t.Fatalf("initial cached discovery = %+v, want compactRoot %q", cached, compactRoot)
		}

		compactRoom := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
		if err := os.RemoveAll(compactRoom); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		for _, name := range []string{"task-1", "hijack-task"} {
			if err := os.MkdirAll(filepath.Join(outside, name), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := createTestDirectoryLink(outside, compactRoom); err != nil {
			t.Fatal(err)
		}

		if _, err := store.SharedTaskAccess(t.Context(), testMetaKey, meta.View.ViewDigest); !errors.Is(err, ErrSharedTaskPathConflict) {
			t.Fatalf("Meta SharedTaskAccess on symlinked room = %v, want ErrSharedTaskPathConflict", err)
		}
		if _, err := store.SharedTaskAccess(t.Context(), testAlterKey, alter.View.ViewDigest); !errors.Is(err, ErrSharedTaskPathConflict) {
			t.Fatalf("alter SharedTaskAccess on symlinked room = %v, want ErrSharedTaskPathConflict", err)
		}
		if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &cached) || !cached.failing || cached.baseRoot != "" || !cached.verified.IsZero() {
			t.Fatalf("cached discovery on symlinked room = %+v, want failing with cleared cache", cached)
		}
		fresh := metaDiscoveryProgress{reported: map[string]bool{}}
		if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &fresh) || !fresh.failing {
			t.Fatalf("fresh discovery on symlinked room = %+v, want failing", fresh)
		}
		if _, err := os.Lstat(filepath.Join(meta.WorkspacePath, "playground", "hijack-task")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("discoverMetaTasks traversed symlinked room directory: %v", err)
		}
		if info, err := os.Lstat(filepath.Join(meta.WorkspacePath, "playground", "task-1")); err != nil || !directoryLink(info) {
			t.Fatalf("existing task-1 link removed on symlink conflict: %v", err)
		}
	})

	t.Run("task_dir_and_ancestor_replaced_by_symlink", func(t *testing.T) {
		state := t.TempDir()
		compactRoot := filepath.Join(state, "t")
		store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot)); err != nil {
			t.Fatal(err)
		}

		alter1 := applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
		alter2 := applyScoped(t, store, scopedView("alter-2", `["alter_ego","agent-1","task-2"]`, alterScope("task-2", "room-1")))
		compactRoom := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))

		// Replace task-1 directory itself with a symlink.
		task1Dir := filepath.Join(compactRoom, "task-1")
		if err := os.RemoveAll(task1Dir); err != nil {
			t.Fatal(err)
		}
		if err := createTestDirectoryLink(t.TempDir(), task1Dir); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SharedTaskAccess(t.Context(), testAlterKey, alter1.View.ViewDigest); !errors.Is(err, ErrSharedTaskPathConflict) {
			t.Fatalf("alter1 SharedTaskAccess on symlinked task dir = %v, want ErrSharedTaskPathConflict", err)
		}
		// linkIntoSiblingTasks refuses to link a symlinked task directory into siblings.
		if err := os.Remove(filepath.Join(alter2.WorkspacePath, "playground", "task-1")); err != nil {
			t.Fatal(err)
		}
		store.linkIntoSiblingTasks(testAlterKey, *alterScope("task-1", "room-1"))
		if _, err := os.Lstat(filepath.Join(alter2.WorkspacePath, "playground", "task-1")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("linkIntoSiblingTasks linked symlinked task dir: %v", err)
		}

		// Replace the compact root ancestor itself with a symlink.
		if err := os.RemoveAll(compactRoot); err != nil {
			t.Fatal(err)
		}
		if err := createTestDirectoryLink(t.TempDir(), compactRoot); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SharedTaskAccess(t.Context(), `["alter_ego","agent-1","task-2"]`, alter2.View.ViewDigest); !errors.Is(err, ErrSharedTaskPathConflict) {
			t.Fatalf("alter2 SharedTaskAccess on symlinked ancestor root = %v, want ErrSharedTaskPathConflict", err)
		}
	})
}

func TestActiveCompactRoomSurvivesUnreadableOrFileLegacyRoot(t *testing.T) {
	runCase := func(t *testing.T, corruptLegacy func(t *testing.T, legacyRoot string), wantBrandNewErr error) {
		t.Helper()
		state := t.TempDir()
		compactRoot := filepath.Join(state, "t")
		legacyRoot := filepath.Join(state, "task-workspaces")

		store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		store.shared.poll = 50 * time.Millisecond
		if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
			t.Fatal(err)
		}

		// Linked compact room-1 and 0-task Meta-only compact room-2.
		meta1 := applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
		alter1 := applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
		if err := os.WriteFile(filepath.Join(alter1.WorkspacePath, "playground", "task-1", "hello.txt"), []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		room2MetaScope := &SharedTaskScope{Version: 1, TenantID: "tenant-1", AgentID: "agent-1", OriginRoomID: "room-2", Role: "meta"}
		meta2 := applyScoped(t, store, scopedView("meta-2", `["meta","agent-1","room","room-2"]`, room2MetaScope))

		corruptLegacy(t, legacyRoot)

		compactRoom1 := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
		compactRoom2 := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-2"))

		// prepareSharedTask + linkSharedTasks for a new sibling in room-1 succeeds.
		alter2 := applyScoped(t, store, scopedView("alter-2", `["alter_ego","agent-1","task-2"]`, alterScope("task-2", "room-1")))
		if target, err := os.Readlink(filepath.Join(alter2.WorkspacePath, "playground", "task-2")); err != nil || target != filepath.Join(compactRoom1, "task-2") {
			t.Fatalf("alter2 link = %q %v", target, err)
		}
		// SharedTaskAccess succeeds for both active compact rooms.
		if access, err := store.SharedTaskAccess(t.Context(), testMetaKey, meta1.View.ViewDigest); err != nil || access.ReadableTasksRoot != compactRoom1 {
			t.Fatalf("room-1 Meta access = %+v %v", access, err)
		}
		if access, err := store.SharedTaskAccess(t.Context(), `["meta","agent-1","room","room-2"]`, meta2.View.ViewDigest); err != nil || access.ReadableTasksRoot != compactRoom2 {
			t.Fatalf("room-2 Meta access = %+v %v", access, err)
		}
		// Meta discovery keeps working in both room-1 and 0-task room-2.
		if err := os.Mkdir(filepath.Join(compactRoom2, "task-3"), 0o700); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 2*time.Second, "room-1 discovers task-2", func() bool {
			target, err := os.Readlink(filepath.Join(meta1.WorkspacePath, "playground", "task-2"))
			return err == nil && target == filepath.Join(compactRoom1, "task-2")
		})
		waitFor(t, 2*time.Second, "room-2 discovers task-3", func() bool {
			target, err := os.Readlink(filepath.Join(meta2.WorkspacePath, "playground", "task-3"))
			return err == nil && target == filepath.Join(compactRoom2, "task-3")
		})
		// live_playground keeps reading room-1 task-1 cleanly.
		if got := string(readWholePlaygroundFile(t, store, PlaygroundFolder{TaskID: "task-1", OriginRoomID: "room-1"}, "hello.txt")); got != "ok" {
			t.Fatalf("ReadPlayground = %q, want ok", got)
		}
		// Confirm a brand-new Room still fails closed against the corrupted legacy root.
		if _, err := store.applyTestView(t.Context(), scopedView("alter-new", `["alter_ego","agent-1","task-new"]`, alterScope("task-new", "room-new")), ""); !errors.Is(err, wantBrandNewErr) {
			t.Fatalf("brand-new room apply = %v, want %v", err, wantBrandNewErr)
		}
	}

	t.Run("regular_file_at_legacy_root", func(t *testing.T) {
		runCase(t, func(t *testing.T, legacyRoot string) {
			if err := os.WriteFile(legacyRoot, []byte("file-at-legacy-root"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, ErrSharedTaskPathConflict)
	})

	t.Run("unreadable_legacy_root", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0000 permission denial requires non-root Unix")
		}
		runCase(t, func(t *testing.T, legacyRoot string) {
			if err := os.MkdirAll(legacyRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(legacyRoot, 0o000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(legacyRoot, 0o700) })
		}, ErrSharedTaskStorageUnavailable)
	})
}

func TestLegacyRoomSQLitePinBeatsStrayCompactEntryAndPinsNewSibling(t *testing.T) {
	strayKinds := []struct {
		name  string
		setup func(t *testing.T, compactRoom string)
	}{
		{
			name: "stray_file",
			setup: func(t *testing.T, compactRoom string) {
				if err := os.MkdirAll(filepath.Dir(compactRoom), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(compactRoom, []byte("stray"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "stray_symlink",
			setup: func(t *testing.T, compactRoom string) {
				if err := os.MkdirAll(filepath.Dir(compactRoom), 0o700); err != nil {
					t.Fatal(err)
				}
				outside := t.TempDir()
				if err := os.MkdirAll(filepath.Join(outside, "decoy-task"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := createTestDirectoryLink(outside, compactRoom); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "stray_directory",
			setup: func(t *testing.T, compactRoom string) {
				if err := os.MkdirAll(filepath.Join(compactRoom, "decoy-task"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range strayKinds {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			compactRoot := filepath.Join(state, "t")
			legacyRoot := filepath.Join(state, "task-workspaces")
			legacyRoom := legacyRoomTasksPath(legacyRoot, "tenant-1", "agent-1", "room-1")
			if err := os.MkdirAll(filepath.Join(legacyRoom, "task-1"), 0o700); err != nil {
				t.Fatal(err)
			}

			store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			store.shared.poll = 50 * time.Millisecond
			if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
				t.Fatal(err)
			}

			meta := applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
			applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
			link1 := filepath.Join(meta.WorkspacePath, "playground", "task-1")
			waitFor(t, time.Second, "initial legacy link", func() bool {
				target, err := os.Readlink(link1)
				return err == nil && target == filepath.Join(legacyRoom, "task-1")
			})
			cached := metaDiscoveryProgress{reported: map[string]bool{}}
			if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &cached) || cached.failing || cached.baseRoot != legacyRoot {
				t.Fatalf("initial cached discovery = %+v, want legacyRoot %q", cached, legacyRoot)
			}

			// Hide legacyRoom and plant a stray entry at the compact Room path.
			hidden := legacyRoom + ".unavailable"
			if err := os.Rename(legacyRoom, hidden); err != nil {
				t.Fatal(err)
			}
			compactRoom := filepath.Join(compactRoot, SharedTaskRoomKey("tenant-1", "agent-1", "room-1"))
			tc.setup(t, compactRoom)

			if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &cached) || !cached.failing || cached.baseRoot != "" || !cached.verified.IsZero() {
				t.Fatalf("cached discovery with hidden legacy and stray compact = %+v, want failing with cleared cache", cached)
			}
			fresh := metaDiscoveryProgress{reported: map[string]bool{}}
			if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &fresh) || !fresh.failing {
				t.Fatalf("fresh discovery with hidden legacy and stray compact = %+v, want failing", fresh)
			}
			if info, err := os.Lstat(link1); err != nil || !directoryLink(info) {
				t.Fatalf("task-1 link lost while legacy hidden: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(meta.WorkspacePath, "playground", "decoy-task")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stray compact entry overrode SQLite legacy pin: %v", err)
			}
			if access, err := store.SharedTaskAccess(t.Context(), testMetaKey, meta.View.ViewDigest); err != nil || access.ReadableTasksRoot != legacyRoom {
				t.Fatalf("SharedTaskAccess = %+v %v, want %q", access, err, legacyRoom)
			}

			// Applying a new sibling while legacyRoom is absent stays pinned to legacy (never t/).
			alter2 := applyScoped(t, store, scopedView("alter-2", `["alter_ego","agent-1","task-2"]`, alterScope("task-2", "room-1")))
			wantLegacyTask2 := filepath.Join(legacyRoom, "task-2")
			if target, err := os.Readlink(filepath.Join(alter2.WorkspacePath, "playground", "task-2")); err != nil || target != wantLegacyTask2 {
				t.Fatalf("new sibling link = %q %v, want %q", target, err, wantLegacyTask2)
			}
			if _, err := os.Lstat(filepath.Join(compactRoom, "task-2")); err == nil {
				t.Fatalf("new sibling created under stray compact path: %s", filepath.Join(compactRoom, "task-2"))
			}
		})
	}
}

func TestSameSharedTaskPathForOSWindowsNormalization(t *testing.T) {
	for _, tc := range []struct {
		name        string
		left, right string
		goos        string
		want        bool
	}{
		{
			name:  "windows_extended_prefix_and_trailing_slash",
			left:  `\\?\C:\Users\Alice\tasks\`,
			right: `c:\users\alice\tasks`,
			goos:  "windows",
			want:  true,
		},
		{
			name:  "windows_device_prefix_and_forward_slashes",
			left:  `\\.\C:\Users\Alice\sub\..\tasks`,
			right: `C:/Users/Alice/tasks/`,
			goos:  "windows",
			want:  true,
		},
		{
			name:  "windows_drive_root_matches_extended_root",
			left:  `\\?\C:\`,
			right: `c:/`,
			goos:  "windows",
			want:  true,
		},
		{
			name:  "windows_drive_root_differs_from_drive_relative",
			left:  `\\?\C:\`,
			right: `c:`,
			goos:  "windows",
			want:  false,
		},
		{
			name:  "windows_extended_unc_matches_unc",
			left:  `\\?\UNC\Server\Share\tasks\`,
			right: `\\server\share\tasks`,
			goos:  "windows",
			want:  true,
		},
		{
			name:  "windows_different_paths",
			left:  `C:\Users\Alice\tasks`,
			right: `C:\Users\Bob\tasks`,
			goos:  "windows",
			want:  false,
		},
		{
			name:  "linux_case_sensitive",
			left:  "/tmp/Alice/tasks",
			right: "/tmp/alice/tasks",
			goos:  "linux",
			want:  false,
		},
		{
			name:  "linux_clean_trailing_slash",
			left:  "/tmp/Alice/tasks/",
			right: "/tmp/Alice/tasks",
			goos:  "linux",
			want:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameSharedTaskPathForOS(tc.left, tc.right, tc.goos); got != tc.want {
				t.Fatalf("sameSharedTaskPathForOS(%q, %q, %q) = %v, want %v", tc.left, tc.right, tc.goos, got, tc.want)
			}
		})
	}
}

func TestDiscoverMetaTasksReusesCachedRoomLayoutWithinInterval(t *testing.T) {
	state := t.TempDir()
	compactRoot := filepath.Join(state, "t")
	legacyRoot := filepath.Join(state, "task-workspaces")

	store, err := OpenViewStore(filepath.Join(state, "context-views.sqlite"), filepath.Join(state, "context-views"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UseSharedTaskStorage(LocalSharedTaskStorage(compactRoot).WithLegacyRoot(legacyRoot)); err != nil {
		t.Fatal(err)
	}

	meta := applyScoped(t, store, scopedView("meta-1", testMetaKey, metaScope()))
	applyScoped(t, store, scopedView("alter-1", testAlterKey, alterScope("task-1", "room-1")))
	// Stop background discovery loops before mutating SQLite and locking s.mu.
	store.closeSharedTasks()

	progress := metaDiscoveryProgress{reported: map[string]bool{}}
	if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &progress) {
		t.Fatal("initial discoverMetaTasks returned false")
	}
	if progress.failing || progress.baseRoot != compactRoot || progress.verified.IsZero() {
		t.Fatalf("initial progress = %+v, want cached compactRoot %q", progress, compactRoot)
	}

	// Drop the SQLite links table and hold s.mu across the cached fast-path pass.
	if _, err := store.db.Exec(`DROP TABLE shared_task_links`); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	done := make(chan bool, 1)
	go func() {
		done <- store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &progress)
	}()
	select {
	case ok := <-done:
		store.mu.Unlock()
		if !ok {
			t.Fatal("cached fast-path discoverMetaTasks returned false")
		}
	case <-time.After(time.Second):
		store.mu.Unlock()
		<-done
		t.Fatal("cached fast-path discoverMetaTasks blocked on s.mu")
	}
	if progress.failing || progress.baseRoot != compactRoot {
		t.Fatalf("cached fast-path progress = %+v, want cache hit without SQLite access", progress)
	}

	// Once verified ages past sharedTaskFullCheckInterval, discovery re-resolves via SQLite and fails safely.
	progress.verified = time.Now().Add(-sharedTaskFullCheckInterval)
	if !store.discoverMetaTasks(t.Context(), testMetaKey, *metaScope(), &progress) {
		t.Fatal("expired discoverMetaTasks returned false on SQLite error")
	}
	if !progress.failing || progress.baseRoot != "" || len(progress.roomComponents) != 0 || !progress.verified.IsZero() {
		t.Fatalf("expired progress = %+v, want failing with cleared cache", progress)
	}
	if info, err := os.Lstat(filepath.Join(meta.WorkspacePath, "playground", "task-1")); err != nil || !directoryLink(info) {
		t.Fatalf("existing task-1 link lost on resolve failure: %v", err)
	}
}
