package native

import (
	"encoding/json"
	"errors"
	"strings"
)

func (x *acpExchange) openSession(spec RunSpec, servers []any) Outcome {
	t := x.turn
	name, conn := t.displayName(), t.proc.conn
	resumed := spec.ResumeID != ""
	var caps acpCapabilities
	if !t.reused {
		var err error
		if caps, err = acpInitializeNamed(t.runCtx, conn, name); err != nil {
			if acpNeedsAuth(err) {
				return x.failed("authentication_required", name+" sign-in is required")
			}
			return x.failed("protocol_incompatible", name+" ACP handshake failed: "+err.Error())
		}
		t.proc.caps = caps
		// Reusing the same live session needs no recovery RPC. Dialects
		// that update instructions via resume still require that capability.
		if caps.supportsPrestart() || t.dialect.PrepareSessionParams == nil {
			t.proc.shape = t.parkShape
		}
	} else {
		caps = t.proc.caps
		spec.Readiness.session(resumed)
	}
	method := "session/new"
	if resumed {
		switch {
		case caps.SessionResume:
			method = "session/resume"
		case caps.LoadSession || t.dialect.LegacyLoadSession:
			method = "session/load"
		default:
			// Let the run loop rebuild history without sending an unsupported RPC.
			return t.resumeRefused(x.failed("session_not_found", name+" does not support session recovery"))
		}
	}
	if !caps.MCPDeclared && t.dialect != nil {
		caps.MCPHTTP = t.dialect.LegacyHTTP
	}
	negotiated, err := caps.mcpServers(servers)
	if err != nil {
		return x.failed("protocol_incompatible", name+": "+err.Error())
	}
	params := map[string]any{"cwd": spec.Dir, "mcpServers": negotiated}
	if t.dialect != nil && t.dialect.PrepareSessionParams != nil {
		t.dialect.PrepareSessionParams(params, spec.SystemPrompt, false)
	}
	if resumed {
		params["sessionId"] = spec.ResumeID
	}
	raw, err := t.dialect.openCall(t.runCtx, conn, t.profile.Env, func() (json.RawMessage, error) {
		return conn.call(t.runCtx, method, params)
	})
	if acpNeedsAuth(err) {
		return x.failed("authentication_required", name+" sign-in is required")
	}
	refusal := ""
	var refused *acpError
	switch {
	case resumed && errors.As(err, &refused):
		refusal = name + " could not load session " + spec.ResumeID + ": " + err.Error()
	case err != nil:
		return x.failed("", name+" "+method+" failed: "+err.Error())
	case method == "session/load":
		t.mu.Lock()
		replayed := t.replayedPrompts
		t.mu.Unlock()
		if replayed == 0 {
			refusal = name + " has no stored session " + spec.ResumeID
		}
	}
	if refusal != "" {
		return t.resumeRefused(x.failed("session_not_found", refusal))
	}
	session := t.dialect.runtimeSession(raw)
	if session.SessionID == "" {
		if !resumed {
			return x.failed("", name+" "+method+" returned no session")
		}
		session.SessionID = spec.ResumeID
	}

	x.sessionID = session.SessionID
	if t.adopted {
		t.proc.shape = t.parkShape
	}
	t.mu.Lock()
	t.sessionID = x.sessionID
	t.mu.Unlock()
	t.proc.mu.Lock()
	t.proc.sessionID = x.sessionID
	session = t.proc.openedSession(session)
	defaultModel := session.currentModel()
	defaultEffort := acpConfigValue(session.ConfigOptions, "thought_level")
	t.proc.systemPromptHash = acpPromptHash(spec.SystemPrompt)
	t.proc.defaultModel = defaultModel
	t.proc.defaultEffort = defaultEffort
	t.proc.appliedModel = defaultModel
	t.proc.appliedEffort = defaultEffort
	t.proc.explicitModelSet = false
	t.proc.explicitEffortSet = false
	t.proc.mu.Unlock()

	return Outcome{}
}

func (x *acpExchange) reuseSession(spec RunSpec) Outcome {
	t := x.turn
	name, conn := t.displayName(), t.proc.conn
	t.proc.mu.Lock()
	sessionID := t.proc.sessionID
	currentPromptHash := t.proc.systemPromptHash
	t.proc.mu.Unlock()

	wantPromptHash := acpPromptHash(spec.SystemPrompt)
	if wantPromptHash != currentPromptHash && t.dialect != nil && t.dialect.PrepareSessionParams == nil {
		// Standard ACP has no separate instruction update RPC.
		x.prompt = acpBuildSystemInstructionsPrompt(x.prompt, spec, false)
		t.proc.mu.Lock()
		t.proc.systemPromptHash = wantPromptHash
		t.proc.mu.Unlock()
	} else if wantPromptHash != currentPromptHash && t.dialect != nil {
		params := map[string]any{
			"sessionId":  sessionID,
			"cwd":        spec.Dir,
			"mcpServers": []any{},
		}
		t.dialect.PrepareSessionParams(params, spec.SystemPrompt, true)
		raw, err := t.dialect.openCall(t.runCtx, conn, t.profile.Env, func() (json.RawMessage, error) {
			return conn.call(t.runCtx, "session/resume", params)
		})
		if acpNeedsAuth(err) {
			return x.failed("authentication_required", name+" sign-in is required")
		}
		var refused *acpError
		if errors.As(err, &refused) {
			return t.resumeRefused(x.failed("session_not_found", name+" could not resume session "+sessionID+": "+err.Error()))
		}
		if err != nil {
			return x.failed("", name+" session/resume failed: "+err.Error())
		}
		session := t.dialect.runtimeSession(raw)

		t.proc.mu.Lock()
		if len(session.ConfigOptions) > 0 || session.Models != nil {
			t.proc.sessionConfig = session
			t.proc.appliedModel = session.currentModel()
			t.proc.appliedEffort = acpConfigValue(session.ConfigOptions, "thought_level")
		}
		t.proc.systemPromptHash = wantPromptHash
		t.proc.mu.Unlock()
	}
	x.sessionID = sessionID
	t.mu.Lock()
	t.sessionID = sessionID
	t.mu.Unlock()

	return Outcome{}
}

// Compare the exact advertised route, including when a legacy caller sends
// an unambiguous short model name. Ambiguous routes never select a provider.
func (s acpSession) modelRoute(model string) string {
	_, route := acpResolveConfigMutation(s.ConfigOptions, "model", model)
	return route
}

func (x *acpExchange) applySessionOptions(spec RunSpec, fresh bool) Outcome {
	t := x.turn
	name, sessionID := t.displayName(), x.sessionID
	t.proc.mu.Lock()
	session := t.proc.sessionConfig
	defaultModel := t.proc.defaultModel
	defaultEffort := t.proc.defaultEffort
	appliedModel := t.proc.appliedModel
	appliedEffort := t.proc.appliedEffort
	explicitModelSet := t.proc.explicitModelSet
	explicitEffortSet := t.proc.explicitEffortSet
	t.proc.mu.Unlock()
	modelRequested := !t.dialect.isDefaultModel(spec.Model)
	targetModel := ""
	if modelRequested {
		targetModel = session.modelRoute(spec.Model)
		if targetModel == "" {
			return x.failed("model_not_offered", name+" model "+spec.Model+" is unavailable or ambiguous")
		}
	} else if explicitModelSet {
		targetModel = defaultModel
	}
	modelChanged := targetModel != "" && targetModel != appliedModel
	if modelChanged {
		options, err := t.configure(sessionID, "model", targetModel)
		if err != nil {
			return x.failed(acpOptionFailure(err), name+" model "+targetModel+" could not be selected: "+err.Error())
		}
		appliedEffort = acpConfigValue(options, "thought_level")
		t.proc.mu.Lock()
		t.proc.appliedModel = targetModel
		t.proc.explicitModelSet = modelRequested
		t.proc.appliedEffort = appliedEffort
		t.proc.mu.Unlock()
	} else if !modelRequested && explicitModelSet {
		t.proc.mu.Lock()
		t.proc.explicitModelSet = false
		t.proc.mu.Unlock()
	}

	effortRequested := spec.Effort != ""
	targetEffort := ""
	if effortRequested {
		targetEffort = spec.Effort
	} else if explicitEffortSet {
		targetEffort = defaultEffort
	}

	// A hot model switch must reapply an explicit effort even if the
	// returned config reflects the prior model. Opening has no prior override.
	if targetEffort != "" && (targetEffort != appliedEffort || (!fresh && modelChanged)) {
		if _, err := t.configure(sessionID, "thought_level", targetEffort); err != nil {
			return x.failed(acpOptionFailure(err), name+" thinking level "+targetEffort+" could not be selected: "+err.Error())
		}
		t.proc.mu.Lock()
		t.proc.appliedEffort = targetEffort
		t.proc.explicitEffortSet = effortRequested
		t.proc.mu.Unlock()
	} else if !effortRequested && explicitEffortSet {
		t.proc.mu.Lock()
		t.proc.explicitEffortSet = false
		t.proc.mu.Unlock()
	}

	return Outcome{}
}

// Called under mu. An ACP child may announce its options before session/new returns.
func (p *acpProcess) openedSession(session acpSession) acpSession {
	if prior := p.sessionConfig; len(session.ConfigOptions) == 0 && (prior.SessionID == "" || prior.SessionID == session.SessionID) {
		session.ConfigOptions = prior.ConfigOptions
	}
	p.sessionConfig = session
	return session
}

func (t *acpTurn) configure(sessionID, option, value string) ([]acpConfigOption, error) {
	t.proc.mu.Lock()
	session := t.proc.sessionConfig
	t.proc.mu.Unlock()
	knownOptions := session.ConfigOptions
	if option == "model" && session.Models != nil && acpModelConfigOption(session) == nil {
		_, err := t.proc.conn.call(t.runCtx, "session/set_model", map[string]string{"sessionId": sessionID, "modelId": value})
		return knownOptions, err
	}
	configID, wireValue := acpResolveConfigMutation(knownOptions, option, value)
	if option == "model" && wireValue == "" {
		return nil, errors.New("model route unavailable or ambiguous")
	}
	raw, err := t.proc.conn.call(t.runCtx, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     wireValue,
	})
	if err != nil {
		return nil, err
	}
	var result struct {
		ConfigOptions []acpConfigOption `json:"configOptions"`
	}
	_ = json.Unmarshal(raw, &result)
	if len(result.ConfigOptions) > 0 {
		t.proc.mu.Lock()
		t.proc.sessionConfig.ConfigOptions = result.ConfigOptions
		t.proc.mu.Unlock()
	}
	return result.ConfigOptions, nil
}

func acpBuildSystemInstructionsPrompt(prompt string, spec RunSpec, resumed bool) string {
	if resumed {
		return prompt
	}
	instructions := strings.TrimSpace(spec.SystemPrompt)
	if instructions == "" {
		var parts []string
		if spec.BaseInstructions != nil && strings.TrimSpace(*spec.BaseInstructions) != "" {
			parts = append(parts, strings.TrimSpace(*spec.BaseInstructions))
		}
		if spec.DeveloperInstructions != nil && strings.TrimSpace(*spec.DeveloperInstructions) != "" {
			parts = append(parts, strings.TrimSpace(*spec.DeveloperInstructions))
		}
		instructions = strings.Join(parts, "\n\n")
	}
	if instructions == "" {
		return prompt
	}
	return "<system_instructions>\n" + instructions + "\n</system_instructions>\n\n<user_message>\n" + prompt + "\n</user_message>"
}
