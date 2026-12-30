package app

import (
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
)

// EffectiveResourcesDigest preserves the legacy digest folding connected apps,
// per-user granted app accounts, and saved web search keys for older Agent
// Services, while RuntimeResourcesDigest folds only the Skill digest and
// deployment-level connected_apps capability so newer Agent Services deliver
// per-user resource changes via turn context without replacing a live Runtime.
func TestEffectiveResourcesDigestFollowsConnectedApps(t *testing.T) {
	skills := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if got := agentregistry.EffectiveResourcesDigest(skills, true, nil); got != skills {
		t.Fatalf("legacy digest with connected apps = %s, want the Skill digest", got)
	}
	without := agentregistry.EffectiveResourcesDigest(skills, false, nil)
	if without == skills || len(without) != 64 {
		t.Fatalf("legacy digest without connected apps = %s", without)
	}
	if again := agentregistry.EffectiveResourcesDigest(skills, false, nil); again != without {
		t.Fatal("legacy digest is not deterministic")
	}
	gmail := agentregistry.EffectiveResourcesDigest(skills, true, []string{"gmail"})
	if gmail == skills || gmail == without || len(gmail) != 64 {
		t.Fatalf("legacy digest with a Gmail account = %s, want distinct digest", gmail)
	}
	calendar := agentregistry.EffectiveResourcesDigest(skills, true, []string{"gmail", "google_calendar"})
	if calendar == gmail || calendar == skills || len(calendar) != 64 {
		t.Fatalf("legacy digest with multiple apps = %s, want distinct digest", calendar)
	}
	withWebKey := agentregistry.EffectiveResourcesDigest(skills, true, nil, "tavily")
	if withWebKey == skills || withWebKey == gmail || len(withWebKey) != 64 {
		t.Fatalf("legacy digest with a saved web search key = %s, want distinct digest", withWebKey)
	}
	withTwoWebKeys := agentregistry.EffectiveResourcesDigest(skills, true, []string{"gmail"}, "tavily", "exa")
	if withTwoWebKeys == withWebKey || withTwoWebKeys == gmail || withTwoWebKeys == skills || len(withTwoWebKeys) != 64 {
		t.Fatalf("legacy digest with apps and web search keys = %s, want distinct digest", withTwoWebKeys)
	}
	if withoutWithKeys := agentregistry.EffectiveResourcesDigest(skills, false, []string{"gmail"}, "tavily"); withoutWithKeys == without || len(withoutWithKeys) != 64 {
		t.Fatalf("legacy digest without connected apps and with web search keys = %s, want distinct from %s", withoutWithKeys, without)
	}

	// RuntimeResourcesDigest tracks only Skill digest + deployment connectedApps.
	if got := agentregistry.RuntimeResourcesDigest(skills, true); got != skills {
		t.Fatalf("runtime digest with connected apps = %s, want the Skill digest", got)
	}
	runtimeWithout := agentregistry.RuntimeResourcesDigest(skills, false)
	if runtimeWithout != without || runtimeWithout == skills || len(runtimeWithout) != 64 {
		t.Fatalf("runtime digest without connected apps = %s, want %s", runtimeWithout, without)
	}
	if again := agentregistry.RuntimeResourcesDigest(skills, false); again != runtimeWithout {
		t.Fatal("runtime digest is not deterministic")
	}
	otherSkills := "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	if got := agentregistry.RuntimeResourcesDigest(otherSkills, true); got != otherSkills {
		t.Fatalf("runtime digest with updated skills = %s, want %s", got, otherSkills)
	}
	if (&App{}).connectionProvidersConfigured() {
		t.Fatal("an App without external sources has no connected apps")
	}
}
