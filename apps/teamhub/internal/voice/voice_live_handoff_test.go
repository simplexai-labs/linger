package voice

import (
	"errors"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/voicelive"
)

func TestDecodeLiveRoomHandoffProgress(t *testing.T) {
	const required = `"room_id":"room_1","instruction":"Review the plan"`
	for _, tt := range []struct {
		name  string
		extra string
		want  bool
	}{
		{"omitted", "", false},
		{"boolean true", `,"report_progress":true`, true},
		{"boolean false", `,"report_progress":false`, false},
		{"provider string true", `,"report_progress":" True "`, true},
		{"provider string false", `,"report_progress":"False"`, false},
		{"non-boolean value stays off", `,"report_progress":1`, false},
		{"continuation stays off", `,"handoff_id":"handoff_1","report_progress":"true"`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args, err := decodeLiveRoomHandoffArguments("{" + required + tt.extra + "}")
			if err != nil || bool(args.ReportProgress) != tt.want || args.RoomID != "room_1" || args.Instruction != "Review the plan" {
				t.Fatalf("decoded arguments = %+v, error = %v", args, err)
			}
		})
	}
	for _, raw := range []string{`{"room_id":"room_1","instruction":" "}`, `{"instruction":"Review the plan"}`, `{"room_id":`} {
		if _, err := decodeLiveRoomHandoffArguments(raw); !errors.Is(err, voicelive.ErrInvalid) {
			t.Errorf("decode %q: got error %v, want invalid arguments", raw, err)
		}
	}
}
