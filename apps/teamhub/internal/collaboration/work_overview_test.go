package collaboration

import (
	"testing"

	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestLiveCategory(t *testing.T) {
	for category, statuses := range map[httpapi.LiveWorkCategory][]string{
		"running": {"running"}, "failed": {"failed"}, "queued": {"queued", "yielded", "loading_local_model"}, "waiting": {"waiting_for_approval", "waiting_background"},
	} {
		for _, status := range statuses {
			if got := liveCategory(status); got != category {
				t.Errorf("%s classified as %s", status, got)
			}
		}
	}
}
