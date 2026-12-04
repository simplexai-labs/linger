package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ZCode's installed NDJSON transport uses {id,method,params} without a
// jsonrpc member. Notifications carry only method/params. Newer renderer
// assets also define clientHello; it is not accepted by the installed server.
type zcodeFrame struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *zcodeRPCError  `json:"error,omitempty"`
}

type zcodeRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *zcodeRPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return "ZCode RPC error " + strconv.Itoa(e.Code)
	}
	return fmt.Sprintf("ZCode RPC error %d: %s", e.Code, e.Message)
}

func (e *zcodeRPCError) reasonCode() string {
	if e == nil || len(e.Data) == 0 {
		return ""
	}
	var data struct {
		Code       string `json:"code"`
		ReasonCode string `json:"reasonCode"`
	}
	if json.Unmarshal(e.Data, &data) != nil {
		return ""
	}
	if data.ReasonCode != "" {
		return data.ReasonCode
	}
	return data.Code
}

var errZCodeClosed = errors.New("ZCode protocol stream closed")

type zcodePending struct {
	done chan zcodeFrame
}

type zcodeConn struct {
	writer    io.Writer
	handlerMu sync.RWMutex
	handle    func(zcodeFrame) error

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  uint64
	pending map[string]zcodePending
	closed  chan struct{}
	readErr error
	closeMu sync.Once
}

func newZCodeConn(writer io.Writer, handle func(zcodeFrame) error) *zcodeConn {
	return &zcodeConn{writer: writer, handle: handle, pending: map[string]zcodePending{}, closed: make(chan struct{})}
}

func (c *zcodeConn) setHandle(handle func(zcodeFrame) error) {
	c.handlerMu.Lock()
	c.handle = handle
	c.handlerMu.Unlock()
}

func (c *zcodeConn) currentHandle() func(zcodeFrame) error {
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	return c.handle
}

func (c *zcodeConn) serve(reader io.Reader) {
	defer c.closeWithError(io.EOF)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), zcodeMaxFrameBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var frame zcodeFrame
		if err := json.Unmarshal(line, &frame); err != nil {
			c.closeWithError(fmt.Errorf("invalid ZCode NDJSON frame: %w", err))
			return
		}
		if frame.Method == "" && len(frame.ID) > 0 {
			c.mu.Lock()
			requestID := zcodeRequestID(frame.ID)
			pending := c.pending[requestID]
			delete(c.pending, requestID)
			c.mu.Unlock()
			if pending.done != nil {
				pending.done <- frame
			}
			continue
		}
		if frame.Method != "" {
			handle := c.currentHandle()
			if handle == nil {
				if len(frame.ID) > 0 {
					_ = c.respondError(frame.ID, -32601, "no active ZCode turn")
				}
				continue
			}
			if err := handle(frame); err != nil {
				c.closeWithError(err)
				return
			}
		}
	}
	if err := scanner.Err(); err != nil {
		c.closeWithError(err)
	}
}

// zcodeRequestID normalizes a JSON string or number ID to the map key used
// when the request was registered. RawMessage preserves the wire quotes, so
// comparing it directly with the generated decimal string drops responses.
func zcodeRequestID(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.TrimSpace(string(raw))
}

func (c *zcodeConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.nextID++
	id := strconv.FormatUint(c.nextID, 10)
	reply := make(chan zcodeFrame, 1)
	c.pending[id] = zcodePending{done: reply}
	c.mu.Unlock()
	release := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	if err := c.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		release()
		return nil, err
	}
	select {
	case frame := <-reply:
		if frame.Error != nil {
			return nil, frame.Error
		}
		return frame.Result, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	case <-c.closed:
		release()
		select {
		case frame := <-reply:
			if frame.Error != nil {
				return nil, frame.Error
			}
			return frame.Result, nil
		default:
		}
		c.mu.Lock()
		err := c.readErr
		c.mu.Unlock()
		if err == nil {
			err = errZCodeClosed
		}
		return nil, err
	}
}

func (c *zcodeConn) notify(method string, params any) error {
	return c.write(map[string]any{"method": method, "params": params})
}

func (c *zcodeConn) respond(id json.RawMessage, result any) error {
	return c.write(map[string]any{"id": id, "result": result})
}

func (c *zcodeConn) respondError(id json.RawMessage, code int, message string) error {
	return c.write(map[string]any{"id": id, "error": zcodeRPCError{Code: code, Message: message}})
}

func (c *zcodeConn) write(value any) error {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return err
	}
	if encoded.Len() > zcodeMaxFrameBytes {
		return errors.New("ZCode outbound frame exceeds the protocol limit")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err := c.writer.Write(encoded.Bytes())
	return err
}

func (c *zcodeConn) closeWithError(err error) {
	c.closeMu.Do(func() {
		c.mu.Lock()
		if err != nil {
			c.readErr = err
		}
		close(c.closed)
		c.mu.Unlock()
	})
}

type zcodeWorkspace struct {
	WorkspacePath     string `json:"workspacePath"`
	WorkspaceKey      string `json:"workspaceKey,omitempty"`
	WorkspaceIdentity string `json:"workspaceIdentity,omitempty"`
	RemoteSessionID   string `json:"remoteSessionId,omitempty"`
	TaskID            string `json:"taskId,omitempty"`
}

func (w zcodeWorkspace) validate() error {
	if strings.TrimSpace(w.WorkspacePath) == "" {
		return errors.New("ZCode workspace path is required")
	}
	if w.WorkspaceKey == "" {
		w.WorkspaceKey = w.WorkspacePath
	}
	return nil
}

type zcodeModelSelection struct {
	ProviderID string `json:"providerId"`
	ModelID    string `json:"modelId"`
	Options    *struct {
		ReasoningLevel string `json:"reasoningLevel"`
	} `json:"options,omitempty"`
}

type zcodeCreatePayload struct {
	WorkspaceID     string             `json:"workspaceId"`
	Cwd             string             `json:"cwd"`
	PermissionScope string             `json:"permissionScope,omitempty"`
	AdditionalDirs  []string           `json:"additionalDirectories,omitempty"`
	Config          zcodeSessionConfig `json:"config,omitempty"`
	MCPServers      []zcodeMCPServer   `json:"mcpServers,omitempty"`
}

type zcodeSessionConfig struct {
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	Thought      string `json:"thought,omitempty"`
	FollowupMode string `json:"followupMode,omitempty"`
	Mode         string `json:"mode,omitempty"`
}

type zcodeMCPServerInput struct {
	Name            string            `json:"name"`
	Type            string            `json:"type,omitempty"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	Cwd             string            `json:"cwd,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	URL             string            `json:"url,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	Scope           string            `json:"scope,omitempty"`
	Isolation       string            `json:"isolation,omitempty"`
	ProtocolVersion string            `json:"protocolVersion,omitempty"`
	AlwaysLoad      *bool             `json:"alwaysLoad,omitempty"`
	TimeoutMs       int               `json:"timeoutMs,omitempty"`
}

type zcodeMCPServer struct {
	Name            string         `json:"name"`
	Type            string         `json:"type,omitempty"`
	Command         string         `json:"command,omitempty"`
	Args            *[]string      `json:"args,omitempty"`
	Cwd             string         `json:"cwd,omitempty"`
	Env             *[]zcodeEnvVar `json:"env,omitempty"`
	URL             string         `json:"url,omitempty"`
	Headers         *[]zcodeEnvVar `json:"headers,omitempty"`
	Scope           string         `json:"scope,omitempty"`
	Isolation       string         `json:"isolation,omitempty"`
	ProtocolVersion string         `json:"protocolVersion,omitempty"`
	AlwaysLoad      *bool          `json:"alwaysLoad,omitempty"`
	TimeoutMs       int            `json:"timeoutMs,omitempty"`
}

type zcodeEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type zcodeCommandEnvelope struct {
	Workspace    zcodeWorkspace `json:"workspace"`
	CommandID    string         `json:"commandId"`
	ClientID     string         `json:"clientId"`
	SessionID    *string        `json:"sessionId"`
	BaseRevision *uint64        `json:"baseRevision,omitempty"`
	BaseLogEpoch string         `json:"baseLogEpoch,omitempty"`
	Type         string         `json:"type"`
	Payload      any            `json:"payload"`
	IssuedAt     int64          `json:"issuedAt"`
}

type zcodeCommandResult struct {
	CommandID          string `json:"commandId"`
	Status             string `json:"status"`
	ReasonCode         string `json:"reasonCode,omitempty"`
	Message            string `json:"message,omitempty"`
	RevisionAtDecision uint64 `json:"revisionAtDecision"`
	Result             *struct {
		Type      string `json:"type"`
		SessionID string `json:"sessionId"`
		Delivery  string `json:"delivery"`
		InputID   string `json:"inputId"`
		MessageID string `json:"messageId"`
	} `json:"result,omitempty"`
	Turn *struct {
		TurnID string `json:"turnId"`
		State  string `json:"state"`
	} `json:"turn,omitempty"`
}

type zcodeCommandResponse struct {
	Results []struct {
		Key struct {
			SessionID *string `json:"sessionId"`
			CommandID string  `json:"commandId"`
		} `json:"key"`
		Result json.RawMessage `json:"result"`
	} `json:"results"`
	Direct *zcodeCommandResult `json:"-"`
}

func (r zcodeCommandResponse) result(commandID string, sessionID *string) (zcodeCommandResult, error) {
	if r.Direct == nil && len(r.Results) == 0 {
		return zcodeCommandResult{}, errors.New("ZCode command returned no single result")
	}
	if r.Direct != nil && len(r.Results) != 0 {
		return zcodeCommandResult{}, errors.New("ZCode command returned multiple results")
	}
	var keyCommandID string
	var keySessionID *string
	var raw json.RawMessage
	if r.Direct != nil {
		keyCommandID = r.Direct.CommandID
		keySessionID = sessionID
		raw, _ = json.Marshal(r.Direct)
	} else {
		keyCommandID = r.Results[0].Key.CommandID
		keySessionID = r.Results[0].Key.SessionID
		raw = r.Results[0].Result
	}
	if keyCommandID != commandID {
		return zcodeCommandResult{}, fmt.Errorf("ZCode command response id %q does not match request %q", keyCommandID, commandID)
	}
	if (keySessionID == nil) != (sessionID == nil) || keySessionID != nil && *keySessionID != *sessionID {
		return zcodeCommandResult{}, errors.New("ZCode command response session does not match request")
	}
	var result zcodeCommandResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return zcodeCommandResult{}, fmt.Errorf("invalid ZCode command result: %w", err)
	}
	if result.CommandID != commandID {
		return zcodeCommandResult{}, fmt.Errorf("ZCode command result id %q does not match request %q", result.CommandID, commandID)
	}
	if result.Status == "" {
		return zcodeCommandResult{}, errors.New("ZCode command result has no status")
	}
	return result, nil
}

type zcodeSnapshot struct {
	Protocol struct {
		Name    string `json:"name"`
		Version int    `json:"version"`
	} `json:"protocol"`
	Session struct {
		SessionID          string         `json:"sessionId"`
		DirectorySessionID string         `json:"directorySessionId,omitempty"`
		Title              string         `json:"title"`
		Mode               string         `json:"mode"`
		Status             string         `json:"status"`
		Workspace          zcodeWorkspace `json:"workspace"`
	} `json:"session"`
	Settings struct {
		Model struct {
			Current   *zcodeModelSelection `json:"current,omitempty"`
			Available []struct {
				Ref           zcodeModelSelection `json:"ref"`
				Label         string              `json:"label"`
				ProviderLabel string              `json:"providerLabel,omitempty"`
				ContextWindow int                 `json:"contextWindow,omitempty"`
				Reasoning     *struct {
					Levels       []zcodeThoughtLevel `json:"levels"`
					DefaultLevel string              `json:"defaultLevel,omitempty"`
				} `json:"reasoning,omitempty"`
			} `json:"available"`
		} `json:"model"`
		ThoughtLevel struct {
			Enabled      bool                `json:"enabled"`
			Current      string              `json:"current,omitempty"`
			DefaultLevel string              `json:"defaultLevel,omitempty"`
			Available    []zcodeThoughtLevel `json:"available"`
		} `json:"thoughtLevel"`
		Mode struct {
			Current string `json:"current"`
		} `json:"mode"`
		Permission *struct {
			Mode string `json:"mode,omitempty"`
		} `json:"permission,omitempty"`
	} `json:"settings"`
	Runtime struct {
		StateRevision uint64 `json:"stateRevision"`
	} `json:"runtime"`
	Projection    zcodeProjection `json:"projection"`
	Messages      []zcodeMessage  `json:"messages"`
	SlashCommands []struct {
		Name string `json:"name"`
	} `json:"slashCommands"`
}

type zcodeThoughtLevel struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type zcodeProjection struct {
	SessionID          string            `json:"sessionId"`
	Status             string            `json:"status"`
	Mode               string            `json:"mode"`
	TurnCount          int               `json:"turnCount"`
	TotalTokenCount    int64             `json:"totalTokenCount"`
	ContextUsed        int64             `json:"contextUsed"`
	ContextWindow      int               `json:"contextWindow"`
	CurrentTurnID      string            `json:"currentTurnId,omitempty"`
	PendingPermissions []zcodePermission `json:"pendingPermissions"`
	ActiveToolCalls    []zcodeToolCall   `json:"activeToolCalls"`
	LastError          *struct {
		Code    string `json:"code,omitempty"`
		Message string `json:"message"`
	} `json:"lastError,omitempty"`
	Control *struct {
		Phase       string `json:"phase"`
		CanStop     bool   `json:"canStop"`
		StopState   string `json:"stopState"`
		ActiveWorks []struct {
			Kind string `json:"kind"`
		} `json:"activeWorks"`
	} `json:"control,omitempty"`
	Usage *struct {
		Cumulative struct {
			InputTokens      int64 `json:"inputTokens"`
			OutputTokens     int64 `json:"outputTokens"`
			CacheReadTokens  int64 `json:"cacheReadTokens"`
			CacheWriteTokens int64 `json:"cacheWriteTokens"`
		} `json:"cumulative"`
	} `json:"usage,omitempty"`
	PendingInteractions []zcodeInteraction `json:"pendingInteractions,omitempty"`
	Rows                []zcodeRow         `json:"rows,omitempty"`
}

type zcodeMessage struct {
	Info struct {
		MessageID string `json:"messageId"`
		SessionID string `json:"sessionId"`
		Role      string `json:"role"`
		Time      struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed,omitempty"`
		} `json:"time"`
		Model *zcodeModelSelection `json:"model,omitempty"`
		Error *struct {
			Code    string `json:"code,omitempty"`
			Message string `json:"message"`
		} `json:"error,omitempty"`
	} `json:"info"`
	Parts []zcodeMessagePart `json:"parts"`
}

type zcodeMessagePart struct {
	PartID    string `json:"partId"`
	MessageID string `json:"messageId"`
	SessionID string `json:"sessionId"`
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	CallID    string `json:"callId,omitempty"`
	Tool      string `json:"tool,omitempty"`
	State     *struct {
		Status      string         `json:"status"`
		Input       map[string]any `json:"input,omitempty"`
		Output      string         `json:"output,omitempty"`
		Error       string         `json:"error,omitempty"`
		StartedAt   int64          `json:"startedAt,omitempty"`
		CompletedAt int64          `json:"completedAt,omitempty"`
	} `json:"state,omitempty"`
	Tokens *struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
		Total int64 `json:"total"`
	} `json:"tokens,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type zcodeToolCall struct {
	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	Status     string `json:"status"`
	StartedAt  int64  `json:"startedAt,omitempty"`
}

type zcodePermission struct {
	InteractionID string                  `json:"interactionId,omitempty"`
	RequestID     string                  `json:"requestId,omitempty"`
	ToolCallID    string                  `json:"toolCallId"`
	ToolName      string                  `json:"toolName"`
	Reason        string                  `json:"reason,omitempty"`
	RiskLevel     string                  `json:"riskLevel,omitempty"`
	Input         map[string]any          `json:"input,omitempty"`
	Options       []zcodePermissionOption `json:"options"`
}

type zcodePermissionOption struct {
	OptionID string `json:"optionId"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
}

type zcodeInteraction struct {
	InteractionID string          `json:"interactionId"`
	Kind          string          `json:"kind"`
	Payload       json.RawMessage `json:"payload"`
}

type zcodeRowBase struct {
	RowID         int64  `json:"rowId"`
	TurnID        string `json:"turnId"`
	ProductTurnID string `json:"productTurnId,omitempty"`
	CreatedAt     int64  `json:"createdAt"`
	CreatedAtSeq  int64  `json:"createdAtSeq"`
}

type zcodeRow struct {
	zcodeRowBase
	Kind                string         `json:"kind"`
	Text                string         `json:"text,omitempty"`
	State               string         `json:"state,omitempty"`
	AssistantResponseID string         `json:"assistantResponseId,omitempty"`
	ToolCallID          string         `json:"toolCallId,omitempty"`
	ToolName            string         `json:"toolName,omitempty"`
	Status              string         `json:"status,omitempty"`
	InputText           string         `json:"inputText,omitempty"`
	Input               map[string]any `json:"input,omitempty"`
	Output              *struct {
		Text string `json:"text"`
	} `json:"output,omitempty"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
	ApprovalInteractionID string `json:"approvalInteractionId,omitempty"`
	Origin                string `json:"origin,omitempty"`
	SourceCommandID       string `json:"sourceCommandId,omitempty"`
	StartedAt             int64  `json:"startedAt,omitempty"`
	EndedAt               int64  `json:"endedAt,omitempty"`
}

type zcodeDelta struct {
	Op        string          `json:"op"`
	Row       *zcodeRow       `json:"row,omitempty"`
	RowID     int64           `json:"rowId,omitempty"`
	FromRowID int64           `json:"fromRowId,omitempty"`
	Path      string          `json:"path,omitempty"`
	Append    string          `json:"append,omitempty"`
	Patch     json.RawMessage `json:"patch,omitempty"`
}

type zcodeConversationFrame struct {
	Topic          string `json:"topic"`
	SubscriptionID string `json:"subscriptionId"`
	FromSeq        int64  `json:"fromSeq"`
	ToSeq          int64  `json:"toSeq"`
	SentAt         int64  `json:"sentAt"`
	Payload        struct {
		Kind     string         `json:"kind"`
		Snapshot *zcodeSnapshot `json:"snapshot,omitempty"`
		Deltas   []zcodeDelta   `json:"deltas,omitempty"`
	} `json:"payload"`
}

func (s *zcodeProjectionState) apply(frame *zcodeConversationFrame) {
	if frame.Payload.Kind == "snapshot" && frame.Payload.Snapshot != nil {
		s.snapshot = frame.Payload.Snapshot
		s.rows = map[int64]zcodeRow{}
		s.emittedText = map[string]int64{}
		s.emittedReasoning = map[string]int64{}
		s.emittedTools = map[string]zcodeToolProjection{}
		for _, row := range frame.Payload.Snapshot.Projection.Rows {
			s.rows[row.RowID] = row
		}
		return
	}
	if frame.Payload.Kind != "deltas" {
		return
	}
	for _, delta := range frame.Payload.Deltas {
		switch delta.Op {
		case "row.appended", "row.upserted":
			if delta.Row != nil {
				s.rows[delta.Row.RowID] = *delta.Row
			}
		case "row.removed":
			for id := range s.rows {
				if id < delta.FromRowID {
					delete(s.rows, id)
				}
			}
		case "row.delta":
			row, ok := s.rows[delta.RowID]
			if !ok {
				continue
			}
			switch delta.Path {
			case "text":
				if row.Kind == "assistantText" || row.Kind == "reasoning" {
					row.Text += delta.Append
				}
			case "inputText":
				if row.Kind == "toolCall" {
					row.InputText += delta.Append
				}
			case "output.text":
				if row.Kind == "toolCall" && row.Output != nil {
					row.Output.Text += delta.Append
				}
			}
			s.rows[delta.RowID] = row
		case "state.updated":
			s.applyPatch(delta.Patch)
		}
	}
}

type zcodeToolProjection struct {
	TextLen   int
	InputLen  int
	OutputLen int
	Started   bool
	Finished  bool
}

type zcodeProjectionState struct {
	snapshot         *zcodeSnapshot
	rows             map[int64]zcodeRow
	emittedText      map[string]int64
	emittedReasoning map[string]int64
	emittedTools     map[string]zcodeToolProjection
}

func (s *zcodeProjectionState) applyPatch(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	if s.snapshot == nil {
		s.snapshot = &zcodeSnapshot{}
	}
	var patch map[string]json.RawMessage
	if json.Unmarshal(raw, &patch) != nil {
		return
	}
	if value, ok := patch["revision"]; ok {
		var revision uint64
		if json.Unmarshal(value, &revision) == nil {
			_ = revision
		}
	}
	if value, ok := patch["currentTurnId"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.CurrentTurnID)
	}
	if value, ok := patch["status"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.Status)
	}
	if value, ok := patch["control"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.Control)
	}
	if value, ok := patch["pendingPermissions"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.PendingPermissions)
	}
	if value, ok := patch["pendingInteractions"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.PendingInteractions)
	}
	if value, ok := patch["activeToolCalls"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.ActiveToolCalls)
	}
	if value, ok := patch["usage"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.Usage)
	}
	if value, ok := patch["contextUsed"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.ContextUsed)
	}
	if value, ok := patch["totalTokenCount"]; ok {
		_ = json.Unmarshal(value, &s.snapshot.Projection.TotalTokenCount)
	}
}

func zcodeCurrentTurn(snapshot *zcodeSnapshot) string {
	if snapshot == nil {
		return ""
	}
	return snapshot.Projection.CurrentTurnID
}

func zcodeCurrentRevision(snapshot *zcodeSnapshot) uint64 {
	if snapshot == nil {
		return 0
	}
	return snapshot.Runtime.StateRevision
}

func zcodeObservedAt(ms int64) time.Time {
	if ms <= 0 {
		return time.Now()
	}
	return time.UnixMilli(ms)
}
