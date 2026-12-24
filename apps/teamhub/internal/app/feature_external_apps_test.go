package app

import (
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
)

// Saving or removing a Composio key changes the effective resources digest so
// the Agent Service updates its deployment-level instructions, while per-user
// app accounts and web search keys leave the digest invariant because they are
// delivered incrementally via turn context without replacing a live Runtime.
func TestEffectiveResourcesDigestFollowsConnectedApps(t *testing.T) {
	skills := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if got := agentregistry.EffectiveResourcesDigest(skills, true, nil); got != skills {
		t.Fatalf("digest with connected apps = %s, want the Skill digest", got)
	}
	without := agentregistry.EffectiveResourcesDigest(skills, false, nil)
	if without == skills || len(without) != 64 {
		t.Fatalf("digest without connected apps = %s", without)
	}
	if again := agentregistry.EffectiveResourcesDigest(skills, false, nil); again != without {
		t.Fatal("digest is not deterministic")
	}
	if gmail := agentregistry.EffectiveResourcesDigest(skills, true, []string{"gmail"}); gmail != skills {
		t.Fatalf("digest with a Gmail account = %s, want invariant Skill digest %s", gmail, skills)
	}
	if calendar := agentregistry.EffectiveResourcesDigest(skills, true, []string{"gmail", "google_calendar"}); calendar != skills {
		t.Fatalf("digest with multiple apps = %s, want invariant Skill digest %s", calendar, skills)
	}
	if withWebKey := agentregistry.EffectiveResourcesDigest(skills, true, nil, "tavily"); withWebKey != skills {
		t.Fatalf("digest with a saved web search key = %s, want invariant Skill digest %s", withWebKey, skills)
	}
	if withTwoWebKeys := agentregistry.EffectiveResourcesDigest(skills, true, []string{"gmail"}, "tavily", "exa"); withTwoWebKeys != skills {
		t.Fatalf("digest with apps and web search keys = %s, want invariant Skill digest %s", withTwoWebKeys, skills)
	}
	if withoutWithKeys := agentregistry.EffectiveResourcesDigest(skills, false, []string{"gmail"}, "tavily"); withoutWithKeys != without {
		t.Fatalf("digest without connected apps and with keys = %s, want %s", withoutWithKeys, without)
	}
	if (&App{}).connectionProvidersConfigured() {
		t.Fatal("an App without external sources has no connected apps")
	}
}
