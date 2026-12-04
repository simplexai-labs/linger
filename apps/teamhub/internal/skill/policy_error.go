package skill

import (
	"errors"
	"slices"
	"strings"
)

// PolicyConflictKind classifies why an Agent's effective Skill set is invalid.
type PolicyConflictKind string

const (
	// PolicyConflictDuplicateSkill reports the same Skill ID selected more than once.
	PolicyConflictDuplicateSkill PolicyConflictKind = "duplicate_skill"
	// PolicyConflictDuplicateName reports two Skills sharing a case-insensitive Runtime name.
	PolicyConflictDuplicateName PolicyConflictKind = "duplicate_name"
	// PolicyConflictCapacityExceeded reports an effective Skill count above MaxSkills.
	PolicyConflictCapacityExceeded PolicyConflictKind = "capacity_exceeded"
	// PolicyConflictUnavailableReference reports one or more broken or disabled Skill references.
	PolicyConflictUnavailableReference PolicyConflictKind = "unavailable_reference"
	// PolicyConflictInvalidConfig reports a Skill binding whose saved config violates its manifest schema.
	PolicyConflictInvalidConfig PolicyConflictKind = "invalid_config"
)

// PolicyConflictDetail carries only safe policy facts (never config values or credentials).
type PolicyConflictDetail struct {
	Kind         PolicyConflictKind
	SkillName    string
	SkillIDs     []string
	References   []string
	CurrentCount int
	Limit        int
}

// policyConflict contains only diagnostic policy facts, never config values or credentials.
type policyConflict struct {
	description string
	detail      PolicyConflictDetail
}

func (e *policyConflict) Error() string { return e.description }
func (e *policyConflict) Unwrap() error { return ErrConflict }

// PolicyConflictDetails extracts safe structured conflict metadata when err wraps a policy conflict.
func PolicyConflictDetails(err error) (PolicyConflictDetail, bool) {
	var conflict *policyConflict
	if !errors.As(err, &conflict) {
		return PolicyConflictDetail{}, false
	}
	detail := conflict.detail
	detail.SkillIDs = slices.Clone(detail.SkillIDs)
	detail.References = slices.Clone(detail.References)
	return detail, true
}

func newPolicyConflict(reason string, detail PolicyConflictDetail, references ...string) error {
	if len(references) > 10 {
		references = references[:10]
	}
	if len(detail.SkillIDs) > 10 {
		detail.SkillIDs = detail.SkillIDs[:10]
	}
	detail.References = slices.Clone(references)
	description := "Skill configuration requires repair: " + reason
	if len(references) > 0 {
		description += " (" + strings.Join(references, ", ") + ")"
	}
	return &policyConflict{description: description, detail: detail}
}
