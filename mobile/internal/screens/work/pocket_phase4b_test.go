package work_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oldwinter/linger/mobile/internal/cache"
	"github.com/oldwinter/linger/mobile/internal/screens/work"
	"github.com/oldwinter/linger/mobile/internal/testutil"
	"github.com/oldwinter/linger/mobile/internal/theme"
)

func TestSyncPocketOutboxPreservesMessagesAndSerializesConcurrentSaves(t *testing.T) {
	srv, err := testutil.NewC2FakeServer(false)
	if err != nil {
		t.Fatalf("NewC2FakeServer: %v", err)
	}
	defer srv.Close()

	cl, err := srv.NewClient()
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	cs, err := cache.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("cache.Open: %v", err)
	}
	defer func() { _ = cs.Close() }()

	// Seed an offline chat message in the shared outbox table (P1-1).
	if err := cs.EnqueueOutbox(context.Background(), "chat_msg_preserve", "message.create", "room_1", map[string]any{
		"raw_message": "Never delete me",
		"segments":    []map[string]string{{"type": "text", "content": "Never delete me"}},
	}); err != nil {
		t.Fatalf("EnqueueOutbox message.create: %v", err)
	}

	var online atomic.Bool
	online.Store(false)

	scr := work.New(work.Deps{
		Client:   cl,
		Cache:    cs,
		TenantID: srv.TenantID,
		Online:   func() bool { return online.Load() },
	})
	defer scr.Close()

	// Rapid concurrent offline edits while disconnected (P1-3).
	for i := 1; i <= 20; i++ {
		scr.SavePocketNoteDraft(fmt.Sprintf("Draft revision %d", i))
	}
	time.Sleep(150 * time.Millisecond)

	// Come back online and race SyncPocketOutbox against final online edits.
	online.Store(true)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = scr.SyncPocketOutbox(context.Background())
	}()
	go func() {
		defer wg.Done()
		scr.SavePocketNoteDraft("Final winning pocket note")
	}()
	wg.Wait()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, pending := scr.CurrentPocketState()
		if st == work.PocketStateSaved && pending == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = scr.SyncPocketOutbox(context.Background())

	// P1-1: Verify the queued "message.create" item is STILL intact in outbox_queue!
	remaining, err := cs.ListOutbox(context.Background())
	if err != nil {
		t.Fatalf("ListOutbox: %v", err)
	}
	foundChat := false
	for _, it := range remaining {
		if it.IdempotencyKey == "chat_msg_preserve" && it.Kind == "message.create" {
			foundChat = true
		}
	}
	if !foundChat {
		t.Fatalf("SyncPocketOutbox destroyed queued message.create outbox entry! remaining=%+v", remaining)
	}
}

func TestPocketNoteOptimisticConflictResolution(t *testing.T) {
	srv, err := testutil.NewC2FakeServer(false)
	if err != nil {
		t.Fatalf("NewC2FakeServer: %v", err)
	}
	defer srv.Close()

	cl, err := srv.NewClient()
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	cs, err := cache.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("cache.Open: %v", err)
	}
	defer func() { _ = cs.Close() }()

	scr := work.New(work.Deps{
		Client:   cl,
		Cache:    cs,
		TenantID: srv.TenantID,
		Online:   func() bool { return true },
	})
	defer scr.Close()
	scr.Refresh(context.Background())

	// Simulate Desktop updating today's Pocket Note while mobile holds an older updated_at.
	srv.ForceBumpTodayPocketNote("Desktop updated version")

	// Mobile saves -> server returns 409 POCKET_NOTE_CONFLICT -> PocketStateConflict!
	scr.SavePocketNoteDraft("Mobile edited version")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := scr.CurrentPocketState()
		if st == work.PocketStateConflict {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st, _ := scr.CurrentPocketState(); st != work.PocketStateConflict {
		t.Fatalf("expected PocketStateConflict on stale expected_updated_at, got %v", st)
	}

	// Render Pocket tab and verify conflict resolution controls ("Reload Latest" / "Keep My Version").
	scr.SelectSegment(work.SegmentPocket)
	tt := testutil.NewPhoneTester(func(c *ui.Context) {
		c.SetTheme(theme.TownLight())
		scr.View(c)
	}, testutil.StandardMobileViewports[1])
	tt.Frame()
	if !tt.HasText("Reload Latest") || !tt.HasText("Keep My Version") {
		t.Fatalf("expected conflict banner controls, texts=%v", tt.Texts())
	}

	// Clicking "Keep My Version" overwrites cleanly without expected_updated_at and transitions to Saved.
	if err := tt.Click("Keep My Version"); err != nil {
		t.Fatalf("click Keep My Version: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		st, pending := scr.CurrentPocketState()
		if st == work.PocketStateSaved && pending == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st, pending := scr.CurrentPocketState(); st != work.PocketStateSaved || pending != 0 {
		t.Fatalf("expected PocketStateSaved with 0 pending after Keep My Version, got state=%v pending=%d", st, pending)
	}
}
