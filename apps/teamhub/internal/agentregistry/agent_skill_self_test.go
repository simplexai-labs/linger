package agentregistry

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestResolveAgentSkillUnbindTarget(t *testing.T) {
	explicit := []store.ListAgentSkillBindingsWithMetadataRow{
		{ID: "binding_alpha", SkillID: "skill_alpha", Name: "release-check", ManifestVersion: "1.0.0", Enabled: true, AccessScope: "owner"},
		{ID: "binding_beta_1", SkillID: "skill_beta_1", Name: "dup-skill", ManifestVersion: "1.0.0", Enabled: true, AccessScope: "owner"},
		{ID: "binding_beta_2", SkillID: "skill_beta_2", Name: "DUP-SKILL", ManifestVersion: "1.0.1", Enabled: false, AccessScope: "tenant"},
	}
	defaults := []store.ListAllowedRequiredPlatformSkillSnapshotPackagesForAgentRow{
		{SkillID: "simplexai_teamhub_files", ManifestVersion: "1.0.5", Name: "teamhub-files", PackageName: "teamhub-files"},
	}

	t.Run("matches explicit binding by binding_id", func(t *testing.T) {
		got, err := resolveAgentSkillUnbindTarget("binding_alpha", explicit, defaults)
		if err != nil || got.ID != "binding_alpha" || got.SkillID != "skill_alpha" {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})

	t.Run("matches explicit binding by skill_id", func(t *testing.T) {
		got, err := resolveAgentSkillUnbindTarget("skill_alpha", explicit, defaults)
		if err != nil || got.ID != "binding_alpha" {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})

	t.Run("matches explicit binding by case-insensitive name", func(t *testing.T) {
		got, err := resolveAgentSkillUnbindTarget("RELEASE-CHECK", explicit, defaults)
		if err != nil || got.ID != "binding_alpha" {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})

	t.Run("rejects ambiguous name with conflicting binding IDs", func(t *testing.T) {
		_, err := resolveAgentSkillUnbindTarget("dup-skill", explicit, defaults)
		var conflict *SkillSetConflictError
		if !errors.Is(err, ErrAgentSkillEffectiveSetInvalid) || !errors.As(err, &conflict) {
			t.Fatalf("err=%v want SkillSetConflictError", err)
		}
		if conflict.Kind != SkillConflictAmbiguousName || !slices.Equal(conflict.ConflictingBindingIDs, []string{"binding_beta_1", "binding_beta_2"}) {
			t.Fatalf("conflict=%+v", conflict)
		}
	})

	t.Run("rejects managed default skill by name or skill_id", func(t *testing.T) {
		for _, ref := range []string{"teamhub-files", "TEAMHUB-FILES", "simplexai_teamhub_files"} {
			_, err := resolveAgentSkillUnbindTarget(ref, explicit, defaults)
			var immutable *DefaultSkillImmutableError
			if !errors.Is(err, ErrDefaultSkillImmutable) || !errors.As(err, &immutable) || immutable.SkillID != "simplexai_teamhub_files" || immutable.Name != "teamhub-files" {
				t.Fatalf("ref=%q err=%v immutable=%+v", ref, err, immutable)
			}
		}
	})

	t.Run("returns not found for unknown or other-agent binding ID", func(t *testing.T) {
		_, err := resolveAgentSkillUnbindTarget("binding_other_agent", explicit, defaults)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err=%v want pgx.ErrNoRows", err)
		}
	})
}
