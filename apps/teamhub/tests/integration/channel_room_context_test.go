package integration_test

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// The channel's Room and its Agent Context exist before the first binding, so
// saving or resuming a binding has to tell the Agent to read the channel again.
func TestChannelBindingRefreshesItsRoomContext(t *testing.T) {
	allowParallelIntegrationTest(t)
	env, pool := newConnectedAnotherMeEnv(t, nil)
	status, _, body := env.request(env.login("alice", alicePassword), http.MethodPost, "/v0/tenants/"+acmeTenant+"/another-me/channels/imessage", nil, "")
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("open Channel Room=%d %s", status, body)
	}
	var room struct {
		ID string `json:"id"`
	}
	decode(t, body, &room)
	var account string
	if err := pool.QueryRow(t.Context(), "SELECT account_id FROM actors WHERE id='actor_acme_alice'").Scan(&account); err != nil {
		t.Fatal(err)
	}
	revision := func() (value int64) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), "SELECT state_revision FROM agent_execution_contexts WHERE context_kind='meta' AND room_id=$1", room.ID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	q := store.New(pool)
	outbound := pgtype.Text{String: room.ID, Valid: true}
	toggle := func(enabled bool) {
		t.Helper()
		if _, err := q.SetIMChannelBindingEnabled(t.Context(), store.SetIMChannelBindingEnabledParams{
			TenantID: acmeTenant, HumanActorID: "actor_acme_alice", Provider: "wechat", ExpectedID: "imc_test", Enabled: enabled, OutboundRoomID: outbound,
		}); err != nil {
			t.Fatal(err)
		}
	}

	before := revision()
	if _, err := q.UpsertIMChannelBinding(t.Context(), store.UpsertIMChannelBindingParams{
		ID: "imc_test", TenantID: acmeTenant, HumanActorID: "actor_acme_alice", AccountID: account, Provider: "wechat",
		SealedCredentials: []byte("sealed"), ConfigJson: []byte(`{"capabilities":["text","file"]}`), OutboundRoomID: outbound,
	}); err != nil {
		t.Fatal(err)
	}
	if got := revision(); got != before+1 {
		t.Fatalf("pairing moved the Context from %d to %d", before, got)
	}
	toggle(false)
	toggle(true)
	if got := revision(); got != before+2 {
		t.Fatalf("resuming moved the Context from %d to %d", before+1, got)
	}
}
