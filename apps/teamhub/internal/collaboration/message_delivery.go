package collaboration

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// Record the choice before message.created places its input. A stale target
// cannot authorize injection into whichever Run happens to replace it.
func recordDelivery(ctx context.Context, q *store.Queries, roomID, messageID string, req httpapi.MessageCreateRequest) error {
	params := store.RecordMessageDeliveryParams{MessageID: messageID, Mode: string(*req.DeliveryMode)}
	if req.TargetRunId != nil {
		runs, err := agentruntimestate.RoomSteering(ctx, q, roomID)
		if err != nil {
			return err
		}
		params.TargetRunID = textValue(*req.TargetRunId)
		if capability, ok := runs[*req.TargetRunId]; !ok {
			params.Reason = textValue("target_not_running")
		} else if capability.Reason != nil {
			params.Reason = textValue(*capability.Reason)
		}
	}
	return q.RecordMessageDelivery(ctx, params)
}

func messageDelivery(ctx context.Context, q *store.Queries, id string) (*httpapi.MessageDelivery, error) {
	d, err := q.GetMessageDelivery(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := &httpapi.MessageDelivery{Mode: httpapi.MessageDeliveryMode(d.Mode), Status: httpapi.MessageDeliveryStatus(d.Status)}
	if d.TargetRunID.Valid {
		out.TargetRunId = &d.TargetRunID.String
		switch d.Status {
		case "queued":
			if d.Reason == "" {
				d.Reason = "not_applied"
			}
		case "uncertain":
			d.Reason = "acknowledgement_missing"
		}
		if d.Reason != "" {
			out.Reason = &d.Reason
		}
	}
	return out, nil
}

func withDelivery(ctx context.Context, q *store.Queries, id string, payload []byte) ([]byte, error) {
	if err := q.FlushMessageDelivery(ctx); err != nil {
		return nil, err
	}
	delivery, err := messageDelivery(ctx, q, id)
	if err != nil || delivery == nil {
		return payload, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	fields["delivery"], err = json.Marshal(delivery)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}
