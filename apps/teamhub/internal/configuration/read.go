package configuration

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/reminder"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

type destination struct {
	snapshot
	Me      store.GetAnotherMeRegistrationRow
	MeName  string
	Ready   bool
	Local   map[string]string
	Pending map[string]bool
}

// Only the destination retains the relation between an opaque portable ID
// and an Actor, a Room Routine or an unplaced draft.
func read(ctx context.Context, q *store.Queries, o store.ConfigurationOwnerRow) (destination, error) {
	d := destination{snapshot: empty(), Local: map[string]string{}, Pending: map[string]bool{}}
	d.Settings.GenerationLanguage = o.Language
	v, err := q.GetVoiceSettings(ctx, store.GetVoiceSettingsParams{AccountID: o.AccountID, TenantID: o.TenantID})
	if err == nil {
		d.Settings.Voice = &voice{v.Language, v.TtsShowReadButton, v.TtsAutoReadReply, v.TtsVolume}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return d, err
	}
	w, err := q.GetWebLocalSearchPreference(ctx, store.GetWebLocalSearchPreferenceParams{TenantID: o.TenantID, HumanActorID: o.ID})
	if err == nil {
		d.Settings.Search = &search{w.Enabled, w.Sources, w.FreeSources, w.ResultLimit}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return d, err
	}
	me, err := q.GetAnotherMeRegistration(ctx, store.GetAnotherMeRegistrationParams{TenantID: o.TenantID, RepresentedHumanActorID: o.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return d, err
	}
	d.Me = me
	ids := map[string]string{}
	if me.ActorID != "" {
		actor, err := q.GetActor(ctx, store.GetActorParams{TenantID: o.TenantID, ID: me.ActorID})
		if err != nil {
			return d, err
		}
		d.MeName = actor.DisplayName
		ids[me.ActorID] = "another_me"
		d.Local["another_me"] = me.ActorID
	}
	imports, err := q.ListConfigurationImports(ctx, o.ID)
	if err != nil {
		return d, err
	}
	for _, row := range imports {
		ids[row.LocalID] = row.PortableID
		if !row.ImportLocked {
			continue
		}
		d.Pending[row.PortableID] = true
		if row.Kind == "agent" {
			var a agent
			if err := json.Unmarshal(row.Draft, &a); err != nil {
				return d, err
			}
			d.Agents[a.ID] = a
		} else {
			var r rule
			if err := json.Unmarshal(row.Draft, &r); err != nil {
				return d, err
			}
			d.Rules[r.ID] = r
		}
	}
	portable := func(prefix, id string) string {
		if ids[id] == "" {
			ids[id] = prefix + "_" + hash([]byte(id))[:20]
		}
		d.Local[ids[id]] = id
		return ids[id]
	}
	agents, err := q.ListConfigurationAgents(ctx, store.ListConfigurationAgentsParams{TenantID: o.TenantID, CreatedByActorID: o.ID})
	if err != nil {
		return d, err
	}
	localAgents := make([]string, 0, len(agents))
	for _, row := range agents {
		localAgents = append(localAgents, row.ActorID)
		a := agent{ID: portable("a", row.ActorID), Type: "general", Name: row.DisplayName, Description: row.Description, Instructions: row.Instructions, Follows: row.FollowsAnotherMeRuntime}
		if figure.MatchString(row.AvatarKey.String) {
			a.Avatar = row.AvatarKey.String
		}
		if !a.Follows {
			a.Provider = row.LocalRuntimeType.String
			a.Model = row.RuntimeModel
			a.Effort = row.RuntimeReasoningEffort.String
		}
		d.Agents[a.ID] = a
	}
	skills, err := q.ListAgentSkillRegistrationsForAgents(ctx, localAgents)
	if err != nil {
		return d, err
	}
	for _, binding := range skills {
		if !binding.IsDefault {
			id := ids[binding.AgentActorID]
			a := d.Agents[id]
			a.Skills = append(a.Skills, skill{binding.SkillID, binding.ManifestVersion})
			d.Agents[id] = a
		}
	}
	rows, err := q.ListConfigurationRules(ctx, store.ListConfigurationRulesParams{TenantID: o.TenantID, OwnerID: o.ID})
	if err != nil {
		return d, err
	}
	for _, row := range rows {
		target := ids[row.MentionActorID.String]
		if row.MentionActorID.Valid && target == "" {
			continue
		}
		r := rule{ID: portable("r", row.ID), Name: row.Name, Instruction: row.Instruction, Target: target, Provider: row.ListenerType}
		if r.Provider != "" {
			if r.Provider == reminder.ListenerGCal {
				r.Provider = "google_calendar"
			}
			// App listener titles can contain the signed-in mailbox label.
			r.Name = r.Provider + " listener"
		} else {
			c := reminder.Cadence{Kind: row.CadenceKind.String, Timezone: row.Timezone, Hour: integer(row.Hour), Minute: integer(row.Minute), IntervalMinutes: integer(row.IntervalMinutes)}
			if len(row.Weekdays) > 0 {
				c.Weekdays = row.Weekdays
			}
			if row.RunAt.Valid {
				t := row.RunAt.Time.UTC()
				c.RunAt = &t
			}
			r.Cadence = &c
		}
		d.Rules[r.ID] = r
	}
	return d, nil
}

func integer(v pgtype.Int4) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int32)
	return &n
}
