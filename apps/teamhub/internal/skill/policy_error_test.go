package skill

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestPolicyConflictDiagnosticsExposeReferencesWithoutConfiguration(t *testing.T) {
	_, err := validateResolvedItems([]Item{{SkillID: "skill_a", Name: "same", Config: map[string]any{"token": "NEVER_EXPOSE"}}, {SkillID: "skill_b", Name: "same"}})
	message := err.Error()
	if !errors.Is(err, ErrConflict) || !strings.Contains(message, "share a Runtime name") || !strings.Contains(message, "skill_a, skill_b") || strings.Contains(message, "NEVER_EXPOSE") {
		t.Fatalf("diagnostic=%s error=%v", message, err)
	}
	detail, ok := PolicyConflictDetails(err)
	if !ok {
		t.Fatalf("expected structured PolicyConflictDetail for %v", err)
	}
	if detail.Kind != PolicyConflictDuplicateName || detail.SkillName != "same" || !slices.Equal(detail.SkillIDs, []string{"skill_a", "skill_b"}) {
		t.Fatalf("detail=%+v", detail)
	}
}

func TestPolicyConflictDetailsCaptureCapacityAndDuplicateSkill(t *testing.T) {
	items := make([]Item, MaxSkills+1)
	for index := range items {
		items[index] = Item{SkillID: fmt.Sprintf("skill_%03d", index), Name: fmt.Sprintf("skill-%03d", index), Source: "explicit"}
	}
	_, err := validateResolvedItems(items)
	detail, ok := PolicyConflictDetails(err)
	if !ok || detail.Kind != PolicyConflictCapacityExceeded || detail.CurrentCount != MaxSkills+1 || detail.Limit != MaxSkills {
		t.Fatalf("capacity detail=%+v ok=%v err=%v", detail, ok, err)
	}

	_, dupErr := validateResolvedItems([]Item{
		{SkillID: "skill_dup", Name: "first", Source: "default"},
		{SkillID: "skill_dup", Name: "second", Source: "explicit"},
	})
	dupDetail, ok := PolicyConflictDetails(dupErr)
	if !ok || dupDetail.Kind != PolicyConflictDuplicateSkill || !slices.Equal(dupDetail.SkillIDs, []string{"skill_dup"}) {
		t.Fatalf("duplicate skill detail=%+v ok=%v err=%v", dupDetail, ok, dupErr)
	}
}
