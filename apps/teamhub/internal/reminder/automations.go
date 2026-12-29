package reminder

import (
	"context"
	"encoding/json"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func capabilities() []httpapi.AutomationCapability {
	sources := []string{ListenerGmail, ListenerOutlook, "google_calendar", ListenerOutlookCalendar, ListenerSlack, ListenerFeishuMail}
	return []httpapi.AutomationCapability{
		{Tier: "P0", TriggerTypes: []string{"once", "daily", "weekly", "every_n_minutes", "every_n_hours"}, Sources: []string{"schedule"}},
		{Tier: "P1", TriggerTypes: []string{"event"}, Sources: sources},
		{Tier: "P2", TriggerTypes: []string{"listener"}, Sources: sources},
	}
}

// Automations lists each visible trigger and its actual polling binding.
// Both views share the Routine switch, so they cannot drift on restart.
func (s *Service) Automations(ctx context.Context, tenantID, actorID, after string, limit int32) (httpapi.AutomationPage, error) {
	page := httpapi.AutomationPage{Items: []httpapi.Automation{}, CapabilityMatrix: capabilities()}
	if limit < 1 || limit > 200 || len(after) > 512 {
		return page, ErrInvalid
	}
	rows, err := store.New(s.pool).ListVisibleAutomations(ctx, store.ListVisibleAutomationsParams{TenantID: tenantID, ActorID: actorID, AfterID: after, PageLimit: limit + 1})
	if err != nil {
		return page, err
	}
	for i, row := range rows {
		if i == int(limit) {
			page.Page.HasMore = true
			page.Page.NextCursor = &rows[i-1].EntryID
			break
		}
		item := automationFromRow(row)
		if row.Tier != "P0" {
			var specs []ListenerSpec
			if err := json.Unmarshal(row.RoomReminder.Trigger, &specs); err != nil {
				return page, err
			}
			if row.Ordinal < 0 || int(row.Ordinal) >= len(specs) {
				return page, ErrInvalid
			}
			projectBinding(&item, row, specs[row.Ordinal])
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func automationFromRow(row store.ListVisibleAutomationsRow) httpapi.Automation {
	routine := PublicRoutine(reminderFromRecord(row.RoomReminder))
	item := httpapi.Automation{
		Id: row.EntryID, Tier: httpapi.AutomationTier(row.Tier), Routine: routine, RoomName: row.RoomName,
		NextRunAt: routine.NextRunAt, LastOutcome: httpapi.AutomationLastOutcome(row.Outcome),
	}
	if routine.Cadence != nil {
		item.Source = "schedule"
		item.Action = "deliver"
		item.TriggerType = string(routine.Cadence.Kind)
	}
	if row.ReasonCode != "" {
		item.ReasonCode = &row.ReasonCode
	}
	if row.LastSuccessAt.Valid {
		item.LastSuccessAt = &row.LastSuccessAt.Time
	}
	return item
}

func projectBinding(item *httpapi.Automation, row store.ListVisibleAutomationsRow, spec ListenerSpec) {
	item.Source = spec.Type
	if item.Source == ListenerGCal {
		item.Source = "google_calendar"
	}
	health := httpapi.AutomationConnectionHealth("connected")
	if !row.Connected {
		health = "disconnected"
		reason := "connection_unavailable"
		item.ReasonCode = &reason
	} else if row.Outcome == "failed" {
		health = "degraded"
	}
	item.ConnectionHealth = &health
	if row.PollNextAt.Valid && item.Routine.Enabled && row.Connected {
		item.NextRunAt = &row.PollNextAt.Time
	}
	if row.Tier == "P2" {
		item.TriggerType = "listener"
		item.Action = "poll"
		seconds := int(row.IntervalSeconds)
		item.Condition.PollIntervalSeconds = &seconds
		return
	}
	item.TriggerType = "event"
	item.Action = "evaluate_event"
	if spec.Channel != "" {
		item.Condition.Channel = &spec.Channel
	}
	if spec.CalendarID != "" {
		item.Condition.CalendarId = &spec.CalendarID
	}
	if len(spec.Events) > 0 {
		item.Condition.Events = &spec.Events
	}
	if spec.Match != nil {
		if spec.Match.Kind != "" {
			item.Condition.Kind = &spec.Match.Kind
		}
		if spec.Match.LabelID != "" {
			item.Condition.LabelId = &spec.Match.LabelID
		}
	}
}

// PublicRoutine projects the same cadence and revision on Room and tenant reads.
func PublicRoutine(value Reminder) httpapi.Routine {
	model := httpapi.Routine{
		Id: value.ID, RoomId: value.RoomID,
		CreatedByActorId: value.CreatedByActorID, Name: value.Name, Instruction: value.Instruction,
		Enabled: value.Enabled, Revision: value.Revision, CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt,
	}
	if value.Listener != nil {
		model.Listener = &httpapi.RoutineListener{App: httpapi.RoutineListenerApp(value.Listener.App)}
	} else {
		cadence := reminderCadenceModel(value.Cadence)
		model.Cadence = &cadence
	}
	if value.MentionActorID != nil {
		mention := *value.MentionActorID
		model.MentionActorId = &mention
	}
	if value.NextRunAt != nil {
		model.NextRunAt = value.NextRunAt
	}
	return model
}

func reminderCadenceModel(value Cadence) httpapi.RoutineCadence {
	model := httpapi.RoutineCadence{
		Kind: httpapi.RoutineCadenceKind(value.Kind), Timezone: value.Timezone,
		Hour: value.Hour, Minute: value.Minute, RunAt: value.RunAt,
	}
	if value.Kind == "every_n_minutes" && value.IntervalMinutes != nil {
		if *value.IntervalMinutes%60 == 0 {
			hours := *value.IntervalMinutes / 60
			model.Kind = httpapi.RoutineCadenceKindEveryNHours
			model.IntervalHours = &hours
		} else {
			minutes := *value.IntervalMinutes
			model.Kind = httpapi.RoutineCadenceKindEveryNMinutes
			model.IntervalMinutes = &minutes
		}
	}
	if len(value.Weekdays) > 0 {
		days := make([]httpapi.RoutineWeekday, 0, len(value.Weekdays))
		for _, day := range value.Weekdays {
			days = append(days, httpapi.RoutineWeekday(day))
		}
		model.Weekdays = &days
	}
	return model
}
