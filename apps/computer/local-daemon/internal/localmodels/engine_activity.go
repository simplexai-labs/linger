package localmodels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"
)

const engineActivityProbeTimeout = 5 * time.Second

// KitRuntimeActivity is the fail-closed response of Kit HTTP
// GET /v1/runtimes/<id>/activity. Engine credentials stay inside the Kit.
type KitRuntimeActivity struct {
	RuntimeID      string          `json:"runtime_id"`
	ModelID        string          `json:"model_id"`
	Checked        bool            `json:"checked"`
	Idle           bool            `json:"idle"`
	ActiveRequests *int            `json:"active_requests"`
	BusySlots      *int            `json:"busy_slots"`
	LastRequestAt  json.RawMessage `json:"last_request_at"`
	Reason         string          `json:"reason"`
}

// RuntimeActivity queries Kit HTTP GET /v1/runtimes/<id>/activity using the
// Kit's authenticated client without touching engine credentials or disk state.
func (c *KitClient) RuntimeActivity(ctx context.Context, modelID string) (KitRuntimeActivity, error) {
	if c == nil || !ValidModelID(modelID) {
		return KitRuntimeActivity{}, errors.New("invalid Kit runtime activity target")
	}
	raw, err := c.get(ctx, "/v1/runtimes/"+modelID+"/activity", "", maxStatusOutputBytes)
	if err != nil {
		return KitRuntimeActivity{}, err
	}
	var activity KitRuntimeActivity
	if err := json.Unmarshal(raw, &activity); err != nil {
		return KitRuntimeActivity{}, err
	}
	return activity, nil
}

// engineActivityIdle queries Kit HTTP GET /v1/runtimes/<id>/activity and
// returns true only when the runtime is affirmatively checked, idle, has zero
// active requests and zero busy slots, and any recorded last_request_at is
// outside cooldown.
func (l *Library) engineActivityIdle(ctx context.Context, tool *Tool, gen uint64, modelID string, cooldown time.Duration) bool {
	if l == nil || tool == nil || !ValidModelID(modelID) || !tool.hasModelServer() {
		return false
	}
	defer l.holdKit()()
	probeCtx, cancel := context.WithTimeout(ctx, engineActivityProbeTimeout)
	defer cancel()
	client, err := l.modelClient(probeCtx, tool, gen)
	if err != nil || client == nil {
		return false
	}
	activity, err := client.RuntimeActivity(probeCtx, modelID)
	if err != nil {
		return false
	}
	return isRuntimeActivityIdle(activity, modelID, l.now(), cooldown)
}

func isRuntimeActivityIdle(activity KitRuntimeActivity, expectedModelID string, now time.Time, cooldown time.Duration) bool {
	if !activity.Checked || !activity.Idle {
		return false
	}
	if activity.ModelID != expectedModelID {
		return false
	}
	if activity.ActiveRequests == nil || *activity.ActiveRequests != 0 {
		return false
	}
	if activity.BusySlots == nil || *activity.BusySlots != 0 {
		return false
	}
	lastAt, present, ok := parseActivityTimestamp(activity.LastRequestAt)
	if !ok {
		return false
	}
	if present && now.Sub(lastAt) < cooldown {
		return false
	}
	return true
}

func parseActivityTimestamp(raw json.RawMessage) (ts time.Time, present bool, ok bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return time.Time{}, false, true
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		if s == "" {
			return time.Time{}, false, true
		}
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, true, false
		}
		return parsed, true, true
	}
	var epoch float64
	if json.Unmarshal(trimmed, &epoch) == nil {
		if math.IsNaN(epoch) || math.IsInf(epoch, 0) || epoch <= 0 {
			return time.Time{}, true, false
		}
		sec, frac := math.Modf(epoch)
		return time.Unix(int64(sec), int64(frac*float64(time.Second))).UTC(), true, true
	}
	return time.Time{}, true, false
}
