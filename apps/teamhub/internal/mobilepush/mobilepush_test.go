package mobilepush

import (
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestClassify(t *testing.T) {
	const human = "actor_human"
	reply := store.GetMobilePushMessageRow{
		RoomSeq: 10, MessageKind: "conversation", FromAgent: true,
		FromDirectAgent: true, DirectHumanActorID: human,
	}
	phone := store.ListPushTargetsForRoomRow{
		HumanActorID: human, PushReplies: true, PushDecisions: true,
		PushGroupMode: "mentions", ReadThroughRoomSeq: 9,
	}
	with := func(change func(*store.GetMobilePushMessageRow)) store.GetMobilePushMessageRow {
		facts := reply
		change(&facts)
		return facts
	}
	withPhone := func(change func(*store.ListPushTargetsForRoomRow)) store.ListPushTargetsForRoomRow {
		target := phone
		change(&target)
		return target
	}
	groupBase := func() store.GetMobilePushMessageRow {
		return with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID = false, ""
		})
	}
	cases := []struct {
		name   string
		facts  store.GetMobilePushMessageRow
		target store.ListPushTargetsForRoomRow
		want   string
	}{
		{"a direct Agent's reply", reply, phone, KindMessage},
		{"direct chat ignores group none mode", reply, withPhone(func(p *store.ListPushTargetsForRoomRow) { p.PushGroupMode = "none" }), KindMessage},
		{"direct chat ignores room mute", reply, withPhone(func(p *store.ListPushTargetsForRoomRow) { p.RoomPushMode = "mute" }), KindMessage},
		{"already read", reply, withPhone(func(p *store.ListPushTargetsForRoomRow) { p.ReadThroughRoomSeq = 10 }), ""},
		{"replies turned off", reply, store.ListPushTargetsForRoomRow{HumanActorID: human, PushDecisions: true}, ""},
		{"another Human's direct chat", with(func(f *store.GetMobilePushMessageRow) { f.DirectHumanActorID = "actor_other" }), phone, ""},
		{"continuing direct message skipped", with(func(f *store.GetMobilePushMessageRow) { f.Continues = true }), phone, ""},
		{"continuing group mention skipped", with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID, f.MentionedActorIds, f.Continues = false, "", []string{human}, true
		}), phone, ""},
		{"a group message that mentions the Human", with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID, f.MentionedActorIds = false, "", []string{human}
		}), phone, KindMessage},
		{"a group message replying to the Human", with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID, f.RepliedActorIds = false, "", []string{human}
		}), phone, KindMessage},
		{"a group message that does not mention or reply under mentions mode", groupBase(), phone, ""},
		{"empty global mode defaults to mentions", groupBase(), withPhone(func(p *store.ListPushTargetsForRoomRow) { p.PushGroupMode = "" }), ""},
		{"group message alerts under global all mode", groupBase(), withPhone(func(p *store.ListPushTargetsForRoomRow) { p.PushGroupMode = "all" }), KindMessage},
		{"group mention muted under global none mode", with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID, f.MentionedActorIds = false, "", []string{human}
		}), withPhone(func(p *store.ListPushTargetsForRoomRow) { p.PushGroupMode = "none" }), ""},
		{"per-room all overrides global mentions", groupBase(), withPhone(func(p *store.ListPushTargetsForRoomRow) {
			p.PushGroupMode = "mentions"
			p.RoomPushMode = "all"
		}), KindMessage},
		{"per-room all overrides global none", groupBase(), withPhone(func(p *store.ListPushTargetsForRoomRow) {
			p.PushGroupMode = "none"
			p.RoomPushMode = "all"
		}), KindMessage},
		{"per-room mentions overrides global none for reply", with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID, f.RepliedActorIds = false, "", []string{human}
		}), withPhone(func(p *store.ListPushTargetsForRoomRow) {
			p.PushGroupMode = "none"
			p.RoomPushMode = "mentions"
		}), KindMessage},
		{"per-room mute overrides global all even on mention", with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID, f.MentionedActorIds = false, "", []string{human}
		}), withPhone(func(p *store.ListPushTargetsForRoomRow) {
			p.PushGroupMode = "all"
			p.RoomPushMode = "mute"
		}), ""},
		{"the Human's own message", with(func(f *store.GetMobilePushMessageRow) { f.FromAgent = false }), phone, ""},
		{"a runtime message", with(func(f *store.GetMobilePushMessageRow) { f.MessageKind = "agent_runtime" }), phone, ""},
		{"a decision", with(func(f *store.GetMobilePushMessageRow) { f.DeciderActorIds = []string{human} }), phone, KindDecision},
		{"a decision bypasses per-room mute and global none", with(func(f *store.GetMobilePushMessageRow) {
			f.FromDirectAgent, f.DirectHumanActorID, f.DeciderActorIds = false, "", []string{human}
		}), withPhone(func(p *store.ListPushTargetsForRoomRow) {
			p.PushGroupMode = "none"
			p.RoomPushMode = "mute"
		}), KindDecision},
		{"a decision, read or not", with(func(f *store.GetMobilePushMessageRow) { f.DeciderActorIds = []string{human} }), store.ListPushTargetsForRoomRow{HumanActorID: human, PushDecisions: true, ReadThroughRoomSeq: 99}, KindDecision},
		{"decisions turned off", with(func(f *store.GetMobilePushMessageRow) { f.DeciderActorIds = []string{human} }), store.ListPushTargetsForRoomRow{HumanActorID: human, PushReplies: true}, ""},
		{"another Human's decision", with(func(f *store.GetMobilePushMessageRow) { f.DeciderActorIds = []string{"actor_other"} }), phone, ""},
	}
	for _, c := range cases {
		if got := Classify(c.facts, c.target); got != c.want {
			t.Errorf("%s: Classify = %q, want %q", c.name, got, c.want)
		}
	}
}
