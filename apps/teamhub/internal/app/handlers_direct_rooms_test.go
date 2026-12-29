package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/collaboration"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

type directRoomPresenceStub struct {
	browseRoomIDs  []string
	composeRoomIDs []string
	intents        []collaboration.RoomPresenceIntent
	sentCount      int
	err            error
}

func (s *directRoomPresenceStub) AuthorizedRoom(_ context.Context, _, roomID string) (store.Room, error) {
	return store.Room{ID: roomID}, nil
}

func (s *directRoomPresenceStub) PrepareRoomPresenceContexts(_ context.Context, roomID string, _ []string) (int, error) {
	s.browseRoomIDs = append(s.browseRoomIDs, roomID)
	s.intents = append(s.intents, collaboration.RoomPresenceIntentBrowse)
	if s.err != nil {
		return 0, s.err
	}
	if s.sentCount > 0 {
		return s.sentCount, nil
	}
	return 1, nil
}

func (s *directRoomPresenceStub) PrepareRoomPresenceContextsWithIntent(_ context.Context, roomID string, _ []string, intent collaboration.RoomPresenceIntent) (int, error) {
	s.composeRoomIDs = append(s.composeRoomIDs, roomID)
	s.intents = append(s.intents, intent)
	if s.err != nil {
		return 0, s.err
	}
	if s.sentCount > 0 {
		return s.sentCount, nil
	}
	return 1, nil
}

func newDirectRoomTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v0/tenants/tenant-1/direct-rooms", nil)
	return c, recorder
}

func TestPrepareOpenedDirectRoomCreated(t *testing.T) {
	app := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stub := &directRoomPresenceStub{}
	result := collaboration.DirectRoom{
		Status: http.StatusCreated,
		Room:   httpapi.Room{Id: "room-new"},
	}

	c, recorder := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c, "acct-1", result, stub)
	if len(stub.intents) != 1 || stub.intents[0] != collaboration.RoomPresenceIntentCompose {
		t.Fatalf("intents=%v, want [compose]", stub.intents)
	}
	if len(stub.composeRoomIDs) != 1 || stub.composeRoomIDs[0] != "room-new" {
		t.Fatalf("composeRoomIDs=%v, want [room-new]", stub.composeRoomIDs)
	}
	if recorder.Code != http.StatusOK || recorder.Body.Len() != 0 {
		t.Fatalf("unexpected HTTP response written: status=%d body=%q", recorder.Code, recorder.Body.String())
	}

	// Must not pollute roomPresence (which drives mobile push suppression).
	now := time.Now()
	if app.roomPresence.presentFor("acct-1", "room-new", now) {
		t.Fatal("Direct Room creation polluted roomPresence.presentFor")
	}
	if app.roomPresence.recentlyPresent("room-new", now) {
		t.Fatal("Direct Room creation polluted roomPresence.recentlyPresent")
	}

	// Repeat within roomPresenceInterval is deduplicated on roomComposePresence.
	c2, _ := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c2, "acct-1", result, stub)
	if len(stub.intents) != 1 {
		t.Fatalf("repeat within interval was not deduplicated: intents=%v", stub.intents)
	}

	// Failure forgets the throttle key so a subsequent attempt proceeds without failing the handler.
	errApp := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	errStub := &directRoomPresenceStub{err: errors.New("broker unavailable")}
	c3, recorder3 := newDirectRoomTestContext()
	errApp.prepareOpenedDirectRoomWith(c3, "acct-1", result, errStub)
	if recorder3.Body.Len() != 0 {
		t.Fatalf("error wrote HTTP body: %q", recorder3.Body.String())
	}
	if len(errStub.intents) != 1 {
		t.Fatalf("first failing call intents=%v, want 1", errStub.intents)
	}

	errStub.err = nil
	c4, _ := newDirectRoomTestContext()
	errApp.prepareOpenedDirectRoomWith(c4, "acct-1", result, errStub)
	if len(errStub.intents) != 2 || errStub.intents[1] != collaboration.RoomPresenceIntentCompose {
		t.Fatalf("retry after failed prepare was throttled: intents=%v", errStub.intents)
	}
}

func TestPrepareOpenedDirectRoomExisting(t *testing.T) {
	app := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stub := &directRoomPresenceStub{}
	result := collaboration.DirectRoom{
		Status: http.StatusOK,
		Room:   httpapi.Room{Id: "room-existing"},
	}

	// First open sends browse-only prepare without polluting roomPresence or roomComposePresence.
	c, recorder := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c, "acct-1", result, stub)
	if len(stub.intents) != 1 || stub.intents[0] != collaboration.RoomPresenceIntentBrowse {
		t.Fatalf("intents=%v, want [browse]", stub.intents)
	}
	if len(stub.browseRoomIDs) != 1 || stub.browseRoomIDs[0] != "room-existing" {
		t.Fatalf("browseRoomIDs=%v, want [room-existing]", stub.browseRoomIDs)
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("unexpected HTTP body written: %q", recorder.Body.String())
	}
	now := time.Now()
	if app.roomPresence.presentFor("acct-1", "room-existing", now) {
		t.Fatal("Direct Room open polluted roomPresence.presentFor")
	}
	if app.roomPresence.recentlyPresent("room-existing", now) {
		t.Fatal("Direct Room open polluted roomPresence.recentlyPresent")
	}
	if !app.roomComposePresence.allow("acct-1\x00room-existing", now) {
		t.Fatal("Direct Room open polluted roomComposePresence")
	}

	// Repeat within roomPresenceInterval is deduplicated on directRoomOpenPresence.
	c2, _ := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c2, "acct-1", result, stub)
	if len(stub.intents) != 1 {
		t.Fatalf("repeat within interval was not deduplicated: intents=%v", stub.intents)
	}

	// Skips completely when client is already actively present in the Room.
	presentApp := &App{}
	presentStub := &directRoomPresenceStub{}
	presentApp.roomPresence.allow("acct-1\x00room-existing", time.Now())
	c3, _ := newDirectRoomTestContext()
	presentApp.prepareOpenedDirectRoomWith(c3, "acct-1", result, presentStub)
	if len(presentStub.intents) != 0 {
		t.Fatalf("prepare sent while account already present: intents=%v", presentStub.intents)
	}

	// Failure forgets directRoomOpenPresence key so a later attempt retries cleanly.
	errApp := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	errStub := &directRoomPresenceStub{err: errors.New("broker unavailable")}
	c4, recorder4 := newDirectRoomTestContext()
	errApp.prepareOpenedDirectRoomWith(c4, "acct-1", result, errStub)
	if recorder4.Body.Len() != 0 {
		t.Fatalf("error wrote HTTP body: %q", recorder4.Body.String())
	}
	if len(errStub.intents) != 1 {
		t.Fatalf("first failing call intents=%v, want 1", errStub.intents)
	}

	errStub.err = nil
	c5, _ := newDirectRoomTestContext()
	errApp.prepareOpenedDirectRoomWith(c5, "acct-1", result, errStub)
	if len(errStub.intents) != 2 || errStub.intents[1] != collaboration.RoomPresenceIntentBrowse {
		t.Fatalf("retry after failed open prepare was throttled: intents=%v", errStub.intents)
	}
}

func TestPrepareOpenedDirectRoomZeroSentForgetsThrottle(t *testing.T) {
	zeroStub := &zeroSentDirectRoomPresenceStub{}
	app := &App{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	created := collaboration.DirectRoom{
		Status: http.StatusCreated,
		Room:   httpapi.Room{Id: "room-zero-created"},
	}
	c1, _ := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c1, "acct-1", created, zeroStub)
	c2, _ := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c2, "acct-1", created, zeroStub)
	if len(zeroStub.intents) != 2 ||
		zeroStub.intents[0] != collaboration.RoomPresenceIntentCompose ||
		zeroStub.intents[1] != collaboration.RoomPresenceIntentCompose {
		t.Fatalf("201 zero-sent calls were throttled: intents=%v", zeroStub.intents)
	}

	existing := collaboration.DirectRoom{
		Status: http.StatusOK,
		Room:   httpapi.Room{Id: "room-zero-existing"},
	}
	c3, _ := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c3, "acct-1", existing, zeroStub)
	c4, _ := newDirectRoomTestContext()
	app.prepareOpenedDirectRoomWith(c4, "acct-1", existing, zeroStub)
	if len(zeroStub.intents) != 4 ||
		zeroStub.intents[2] != collaboration.RoomPresenceIntentBrowse ||
		zeroStub.intents[3] != collaboration.RoomPresenceIntentBrowse {
		t.Fatalf("200 zero-sent calls were throttled: intents=%v", zeroStub.intents)
	}
}

type zeroSentDirectRoomPresenceStub struct {
	intents []collaboration.RoomPresenceIntent
}

func (s *zeroSentDirectRoomPresenceStub) AuthorizedRoom(_ context.Context, _, roomID string) (store.Room, error) {
	return store.Room{ID: roomID}, nil
}

func (s *zeroSentDirectRoomPresenceStub) PrepareRoomPresenceContexts(_ context.Context, _ string, _ []string) (int, error) {
	s.intents = append(s.intents, collaboration.RoomPresenceIntentBrowse)
	return 0, nil
}

func (s *zeroSentDirectRoomPresenceStub) PrepareRoomPresenceContextsWithIntent(_ context.Context, _ string, _ []string, intent collaboration.RoomPresenceIntent) (int, error) {
	s.intents = append(s.intents, intent)
	return 0, nil
}

func TestPrepareOpenedDirectRoomGuards(t *testing.T) {
	app := &App{}
	stub := &directRoomPresenceStub{}
	c, _ := newDirectRoomTestContext()

	app.prepareOpenedDirectRoom(c, "acct-1", collaboration.DirectRoom{
		Status: http.StatusCreated,
		Room:   httpapi.Room{Id: "room-1"},
	})
	app.prepareOpenedDirectRoomWith(c, "acct-1", collaboration.DirectRoom{
		Status: http.StatusCreated,
		Room:   httpapi.Room{Id: "room-1"},
	}, nil)
	app.prepareOpenedDirectRoomWith(c, "acct-1", collaboration.DirectRoom{
		Status: http.StatusCreated,
		Room:   httpapi.Room{},
	}, stub)

	if len(stub.intents) != 0 {
		t.Fatalf("guarded calls invoked preparer: intents=%v", stub.intents)
	}
}
