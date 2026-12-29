package agentregistry

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestValidModelSwitchTarget(t *testing.T) {
	t.Parallel()
	badEffort := "not valid"
	if !validModelSwitchTarget(api.ModelSwitchRuntime{RuntimeType: "pi", RuntimeModel: "pi-default"}) {
		t.Fatal("valid target without an explicit effort rejected")
	}
	for _, target := range []api.ModelSwitchRuntime{
		{RuntimeType: "unknown", RuntimeModel: "model"},
		{RuntimeType: "pi", RuntimeModel: " "},
		{RuntimeType: "pi", RuntimeModel: strings.Repeat("m", 121)},
		{RuntimeType: "pi", RuntimeModel: "model", ReasoningEffort: &badEffort},
	} {
		if validModelSwitchTarget(target) {
			t.Errorf("accepted invalid target %+v", target)
		}
	}
}

func TestSwitchSelectionIDs(t *testing.T) {
	t.Parallel()
	items := []api.ModelSwitchSelection{{AgentId: "agent-1"}}
	if !switchSelectionIDs(items, false)["agent-1"] || switchSelectionIDs(items, true) != nil {
		t.Fatal("only an initial preview may omit the revision")
	}
	items[0].ExpectedConfigurationRevision = 1
	if !switchSelectionIDs(items, true)["agent-1"] || switchSelectionIDs(append(items, items[0]), true) != nil {
		t.Fatal("a reviewed agent must occur exactly once")
	}
	items[0].AgentId = "bad id"
	if switchSelectionIDs(items, true) != nil || switchSelectionIDs(nil, true) != nil {
		t.Fatal("accepted an invalid or empty selection")
	}
}

func TestModelSwitchRequiresReadyRuntime(t *testing.T) {
	t.Parallel()
	target := api.ModelSwitchRuntime{RuntimeType: "pi", RuntimeModel: "pi-default"}
	for _, status := range []string{"authentication_required", "not_installed", "incompatible", "error", "unknown", "ready"} {
		diagnostics := []byte(`[{"type":"pi","status":"` + status + `"},{"type":"codex","status":"ready"}]`)
		want := api.SwitchModelUnavailable
		if status == "ready" {
			want = api.SwitchEligible
		}
		if _, reason := modelSwitchEffort(diagnostics, target); reason != want {
			t.Errorf("%s with fallback model: got %s, want %s", status, reason, want)
		}
	}

	high, invalid := "high", "ultra"
	explicit := []byte(`[
		{"type":"pi","status":"ready","models":[
			{"id":"byok","label":"BYOK","allowed_reasoning_effort":["low","high"],"default_reasoning_effort":"low"}
		]},
		{"type":"claude","status":"authentication_required","models":[{"id":"sonnet","label":"Sonnet"}]}
	]`)
	target = api.ModelSwitchRuntime{RuntimeType: "pi", RuntimeModel: "byok", ReasoningEffort: &high}
	if effort, reason := modelSwitchEffort(explicit, target); reason != api.SwitchEligible || effort == nil || *effort != high {
		t.Errorf("ready explicit model with allowed effort: got (%v, %s)", effort, reason)
	}
	target.ReasoningEffort = &invalid
	if _, reason := modelSwitchEffort(explicit, target); reason != api.SwitchUnsupportedEffort {
		t.Errorf("ready explicit model with unsupported effort: got %s", reason)
	}
	target = api.ModelSwitchRuntime{RuntimeType: "claude", RuntimeModel: "sonnet"}
	if _, reason := modelSwitchEffort(explicit, target); reason != api.SwitchModelUnavailable {
		t.Errorf("unready explicit model: got %s", reason)
	}
}

func TestModelSwitchFollowerJSON(t *testing.T) {
	t.Parallel()
	owned := []store.ListSponsorModelSwitchAgentsRow{{ActorID: "a", DisplayName: "Analyst", FollowsAnotherMeRuntime: true}}
	for _, selected := range []bool{false, true} {
		result := api.ModelSwitchResult{
			Items:               []api.ModelSwitchItem{},
			UnselectedFollowers: unselectedModelSwitchFollowers(owned, map[string]bool{"a": selected}),
		}
		body, err := json.Marshal(result)
		if err != nil || !bytes.Contains(body, []byte(`"items":[]`)) {
			t.Fatalf("empty result: %s, %v", body, err)
		}
		if selected {
			if bytes.Contains(body, []byte(`"unselected_followers"`)) {
				t.Errorf("all followers selected: %s", body)
			}
		} else if !bytes.Contains(body, []byte(`"unselected_followers":[{"agent_id":"a","name":"Analyst"}]`)) {
			t.Errorf("expected one unselected follower: %s", body)
		}
	}
}
