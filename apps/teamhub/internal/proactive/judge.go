package proactive

import (
	"context"
	"errors"
	"time"

	"github.com/simplexai-labs/linger/contracts-go/nodeservicesinternal"
)

// AgentEventJudge adapts the Agent Service's event rules call to an EventJudge.
func AgentEventJudge(call func(context.Context, *nodeservicesinternal.JudgeProactiveEventParams, nodeservicesinternal.ProactiveEventJudgeRequest) (nodeservicesinternal.ProactiveEventJudgement, error)) EventJudge {
	return func(ctx context.Context, request EventJudgeRequest) (string, error) {
		var body nodeservicesinternal.ProactiveEventJudgeRequest
		body.Specific = request.Specific
		body.OpenItems = make([]struct {
			Content    string     `json:"content"`
			DueAt      *time.Time `json:"dueAt,omitempty"`
			DueText    *string    `json:"dueText,omitempty"`
			SourceDate *string    `json:"sourceDate,omitempty"`
		}, len(request.OpenItems))
		for i, item := range request.OpenItems {
			open := &body.OpenItems[i]
			open.Content = item.Content
			open.DueAt = item.DueAt
			open.DueText = item.DueText
			open.SourceDate = item.SourceDate
		}
		params := &nodeservicesinternal.JudgeProactiveEventParams{}
		if request.SummaryRunes > 0 {
			params.XLingerEventSummaryRunes = &request.SummaryRunes
		}
		judgement, err := call(ctx, params, body)
		if err != nil {
			return "", err
		}
		if judgement.Instructions == "" {
			return "", errors.New("proactive event rules are empty")
		}
		return judgement.Instructions, nil
	}
}
