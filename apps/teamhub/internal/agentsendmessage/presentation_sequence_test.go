package agentsendmessage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPresentationPauseDurations(t *testing.T) {
	if got := pauseDuration(PresentationPauseNone); got != 0 {
		t.Fatalf("none duration = %v, want 0", got)
	}
	if got := pauseDuration(PresentationPauseBrief); got != time.Second {
		t.Fatalf("brief duration = %v, want 1s", got)
	}
	if got := pauseDuration(PresentationPauseNatural); got != 1500*time.Millisecond {
		t.Fatalf("natural duration = %v, want 1.5s", got)
	}
}

func TestHashItemsTracksMessageSourceAndContent(t *testing.T) {
	items := []PresentationItem{{Content: "first", PauseBefore: PresentationPauseNone}, {Content: "second", PauseBefore: PresentationPauseBrief}}
	base := string(hashItems("room_1", "", items))
	if base == string(hashItems("room_1", "message_source", items)) {
		t.Fatal("business source must be part of idempotency")
	}
	items[1].Content = "changed"
	if base == string(hashItems("room_1", "", items)) {
		t.Fatal("message content must change request hash")
	}
}

var errPresentationOrderStop = errors.New("stop after lock order")

type presentationOrderRow struct {
	values []any
}

func (row presentationOrderRow) Scan(dest ...any) error {
	if len(dest) != len(row.values) {
		return fmt.Errorf("scan destinations=%d values=%d", len(dest), len(row.values))
	}
	for index, destination := range dest {
		target := reflect.ValueOf(destination).Elem()
		value := reflect.ValueOf(row.values[index])
		if !value.IsValid() {
			target.SetZero()
			continue
		}
		if !value.Type().AssignableTo(target.Type()) {
			return fmt.Errorf("scan value %d type=%s destination=%s", index, value.Type(), target.Type())
		}
		target.Set(value)
	}
	return nil
}

type presentationOrderTx struct {
	pgx.Tx
	calls []string
}

func (tx *presentationOrderTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	tx.calls = append(tx.calls, sql)
	if strings.Contains(sql, "pg_advisory_xact_lock_shared") {
		return pgconn.NewCommandTag("SELECT 1"), nil
	}
	return pgconn.CommandTag{}, errPresentationOrderStop
}

func (tx *presentationOrderTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	tx.calls = append(tx.calls, sql)
	if strings.Contains(sql, "FOR KEY SHARE") {
		return presentationOrderRow{values: []any{
			"room-1", "tenant-1", "agent-1", "agent", "Agent",
			pgtype.Text{}, pgtype.Text{}, pgtype.Timestamptz{}, "sponsor-1",
		}}
	}
	if strings.Contains(sql, "SELECT id") {
		return presentationOrderRow{values: []any{"room-1"}}
	}
	return presentationOrderRow{}
}

func TestPresentationSequenceLocksAuthorityBeforeRoomMutationFence(t *testing.T) {
	tx := &presentationOrderTx{}
	service := &PresentationSequenceService{pool: &pgxpool.Pool{}}
	_, err := service.CreateAuthorizedInTx(t.Context(), tx, AuthorizedPresentationSequenceInput{
		RoomID: "room-1", TenantID: "tenant-1", AgentActorID: "agent-1", AgentManagementID: "management-1",
		IdempotencyKey: "presentation-order",
		Items: []PresentationItem{
			{Content: "first", PauseBefore: PresentationPauseNone},
			{Content: "second", PauseBefore: PresentationPauseBrief},
		},
	})
	if !errors.Is(err, errPresentationOrderStop) {
		t.Fatalf("CreateAuthorizedInTx error=%v want=%v", err, errPresentationOrderStop)
	}
	authorityIndex, fenceIndex := -1, -1
	for index, sql := range tx.calls {
		if strings.Contains(sql, "FOR KEY SHARE") {
			authorityIndex = index
		}
		if strings.Contains(sql, "pg_advisory_xact_lock_shared") {
			fenceIndex = index
		}
	}
	if authorityIndex < 0 || fenceIndex < 0 || authorityIndex > fenceIndex {
		t.Fatalf("lock order calls=%q authority=%d fence=%d", tx.calls, authorityIndex, fenceIndex)
	}
}
