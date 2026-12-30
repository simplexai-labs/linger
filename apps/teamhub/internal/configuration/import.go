package configuration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	skillpolicy "github.com/simplexai-labs/linger/apps/teamhub/internal/skill"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
	"golang.org/x/text/unicode/norm"
)

var (
	// ErrForbidden indicates the caller does not own this installation.
	ErrForbidden = errors.New("installation owner required")
	// ErrConflict requires a new review or a valid local binding.
	ErrConflict = errors.New("configuration conflict")
	// ErrReuse indicates that a receipt belongs to a different request.
	ErrReuse = errors.New("idempotency key reused")
)

// Service keeps configuration operations on the TeamHub host.
type Service struct {
	pool *pgxpool.Pool
	root string
}

// New constructs the configuration service with a host-controlled root.
func New(pool *pgxpool.Pool, root string) *Service { return &Service{pool: pool, root: root} }

func owner(ctx context.Context, q *store.Queries, tenant, human string) (store.ConfigurationOwnerRow, error) {
	o, err := q.ConfigurationOwner(ctx, store.ConfigurationOwnerParams{TenantID: tenant, ID: human})
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrForbidden
	}
	return o, err
}

type plan struct {
	api.ConfigurationPlan
	agents []agent
	rules  []rule
}

func nameKey(s string) string { return strings.ToLower(norm.NFC.String(strings.TrimSpace(s))) }

func diff(s snapshot, d destination) plan {
	auth, _ := requirements(s)
	p := plan{ConfigurationPlan: api.ConfigurationPlan{Conflicts: []string{}, OverwriteSettings: []string{}, ReauthorizeRequired: auth, RedownloadRequired: []string{}}}
	if s.Settings.GenerationLanguage != "" && s.Settings.GenerationLanguage != d.Settings.GenerationLanguage {
		p.OverwriteSettings = append(p.OverwriteSettings, "generation_language")
	}
	if s.Settings.Voice != nil && !reflect.DeepEqual(s.Settings.Voice, d.Settings.Voice) {
		p.OverwriteSettings = append(p.OverwriteSettings, "voice")
	}
	if s.Settings.Search != nil && !reflect.DeepEqual(s.Settings.Search, d.Settings.Search) {
		p.OverwriteSettings = append(p.OverwriteSettings, "web_search")
	}
	names := map[string]bool{nameKey(d.MeName): true}
	for _, a := range d.Agents {
		names[nameKey(a.Name)] = true
	}
	blocked := map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(s.Agents)) {
		a := s.Agents[id]
		current, exists := d.Agents[id]
		same := exists && reflect.DeepEqual(current, a)
		switch {
		case same && (!d.Pending[id] || !d.Ready):
			p.Unchanged++
		case !same && (exists || names[nameKey(a.Name)]):
			p.Conflicts = append(p.Conflicts, a.Name)
			blocked[id] = true
		default:
			names[nameKey(a.Name)] = true
			p.agents = append(p.agents, a)
			if !d.Ready {
				p.PendingAgents++
			} else {
				p.NewAgents++
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.Rules)) {
		r := s.Rules[id]
		current, exists := d.Rules[id]
		switch {
		case exists && reflect.DeepEqual(current, r):
			p.Unchanged++
		case exists || blocked[r.Target]:
			p.Conflicts = append(p.Conflicts, r.Name)
		default:
			p.rules = append(p.rules, r)
			p.LockedAutomations++
		}
	}
	return p
}

func resolve(ctx context.Context, tx pgx.Tx, o store.ConfigurationOwnerRow, d destination, diagnostics []byte, p *plan) (map[string][]api.AgentSkillRegistration, error) {
	q := store.New(tx)
	bindings := map[string][]api.AgentSkillRegistration{}
	// A pending definition already occupies its slot when it is placed.
	total := len(d.Agents)
	for _, a := range p.agents {
		if !d.Pending[a.ID] {
			total++
		}
		if total > agentregistry.MaxSponsorGeneralAgents {
			return nil, agentregistry.ErrAgentLimitReached
		}
		if !a.Follows && !agentregistry.OffersModel(diagnostics, a.Provider, a.Model) {
			p.RedownloadRequired = append(p.RedownloadRequired, a.Provider+"/"+a.Model)
		}
		var explicit []skillpolicy.Item
		for _, k := range a.Skills {
			m, err := agentregistry.ResolveInitialSkill(ctx, q, store.GetExplicitBindableSkillManifestParams{TenantID: o.TenantID, SponsorActorID: o.ID, SkillID: k.ID, ManifestVersion: k.Version})
			if err != nil {
				return nil, err
			}
			bindings[a.ID] = append(bindings[a.ID], m)
			explicit = append(explicit, skillpolicy.Item{SkillID: m.SkillId, Name: m.Name})
		}
		if _, err := agentregistry.NormalizeAgentSkillRegistrations(bindings[a.ID]); err != nil {
			return nil, err
		}
		if err := skillpolicy.ValidateInitialInTx(ctx, tx, a.Type, explicit); err != nil {
			return nil, err
		}
		if d.Ready && !agentregistry.ValidAgentRuntimeConfig(registration(a, d.Me, bindings[a.ID]).Runtime) {
			return nil, ErrInvalid
		}
	}
	slices.Sort(p.RedownloadRequired)
	p.RedownloadRequired = slices.Compact(p.RedownloadRequired)
	return bindings, nil
}

// Import performs the same validation and diff for read-only preview and atomic apply.
// An apply must carry both a digest and a request key.
func (s *Service) Import(ctx context.Context, tenant, human, bundle, digest, key string) (api.ConfigurationPlan, error) {
	result, err := s.importOnce(ctx, tenant, human, bundle, digest, key)
	switch {
	case errors.Is(err, agentregistry.ErrAgentLimitReached), errors.Is(err, agentregistry.ErrAgentPlacementTargetUnavailable):
		return result, ErrConflict
	case errors.Is(err, agentregistry.ErrAgentRegistrationManifestNotFound), errors.Is(err, agentregistry.ErrSkillManifestNotCurrent),
		errors.Is(err, agentregistry.ErrInvalidAgentSkillRegistration), errors.Is(err, skillpolicy.ErrConflict), errors.Is(err, skillpolicy.ErrDependency):
		return result, ErrInvalid
	}
	return result, err
}

func (s *Service) importOnce(ctx context.Context, tenant, human, bundle, digest, key string) (api.ConfigurationPlan, error) {
	var result api.ConfigurationPlan
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	if key != "" {
		// Each statement after an advisory lock must see the previous holder's commit.
		opts = pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	}
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	o, err := owner(ctx, q, tenant, human)
	if err != nil {
		return result, err
	}
	raw, err := base64.StdEncoding.DecodeString(bundle)
	if err != nil {
		return result, ErrInvalid
	}
	incoming, err := unpack(raw)
	if err != nil {
		return result, err
	}
	receipt := fingerprint([]string{hash(raw), digest})
	if key != "" {
		locks := []string{"configuration:" + human, "agent-sponsor|" + human}
		if incoming.Settings.Search != nil {
			locks = append(locks, "web-local-search|"+tenant+"|"+human)
		}
		for _, lock := range locks {
			if err := q.AcquireAdvisoryTransactionLock(ctx, lock); err != nil {
				return result, err
			}
		}
		prior, err := q.GetConfigurationReceipt(ctx, store.GetConfigurationReceiptParams{OwnerID: human, RequestKey: key})
		if err == nil {
			if prior.Digest != receipt {
				return result, ErrReuse
			}
			err = json.Unmarshal(prior.Result, &result)
			return result, err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return result, err
		}
		// Authorization precedes bundle parsing. Refresh the owner's language
		// because a concurrent import may have changed it while we waited.
		o, err = owner(ctx, q, tenant, human)
		if err != nil {
			return result, err
		}
	}
	d, err := read(ctx, q, o)
	if err != nil {
		return result, err
	}
	var diagnostics []byte
	if d.Me.ComputerID.Valid {
		c, err := q.GetAgentRuntimeLocalComputer(ctx, d.Me.ComputerID.String)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return result, err
		}
		d.Ready = agentregistry.CanPlaceAgent(c, tenant, human, d.Me.WorkspaceGrantID.String)
		if d.Ready {
			diagnostics = c.RuntimeDiagnostics
		}
	}
	p := diff(incoming, d)
	bindings, err := resolve(ctx, tx, o, d, diagnostics, &p)
	if err != nil {
		return result, err
	}
	p.PreviewDigest = fingerprint([]any{human, hash(raw), d, p.ConfigurationPlan, bindings})
	if p.PreviewDigest == "" {
		return result, ErrInvalid
	}
	if key == "" {
		return p.ConfigurationPlan, nil
	}
	if p.PreviewDigest != digest {
		return result, ErrConflict
	}
	if err := apply(ctx, tx, q, o, d, incoming.Settings, p, bindings); err != nil {
		return result, err
	}
	body, err := json.Marshal(p.ConfigurationPlan)
	if err != nil {
		return result, err
	}
	if err := q.SaveConfigurationReceipt(ctx, store.SaveConfigurationReceiptParams{OwnerID: human, RequestKey: key, Digest: receipt, Result: body}); err != nil {
		return result, err
	}
	return p.ConfigurationPlan, tx.Commit(ctx)
}

func apply(ctx context.Context, tx pgx.Tx, q *store.Queries, o store.ConfigurationOwnerRow, d destination, prefs settings, p plan, bindings map[string][]api.AgentSkillRegistration) error {
	for _, field := range p.OverwriteSettings {
		var err error
		switch field {
		case "generation_language":
			err = q.SetAccountGenerationLanguage(ctx, store.SetAccountGenerationLanguageParams{AccountID: o.AccountID, Language: prefs.GenerationLanguage})
		case "voice":
			v := prefs.Voice
			err = q.SaveConfigurationVoice(ctx, store.SaveConfigurationVoiceParams{AccountID: o.AccountID, TenantID: o.TenantID, Language: v.Language, TtsShowReadButton: v.ShowReadButton, TtsAutoReadReply: v.AutoReadReply, TtsVolume: v.Volume})
		case "web_search":
			w := prefs.Search
			err = q.UpsertWebLocalSearchPreference(ctx, store.UpsertWebLocalSearchPreferenceParams{TenantID: o.TenantID, HumanActorID: o.ID, Enabled: w.Enabled, Sources: w.Sources, FreeSources: w.FreeSources, ResultLimit: w.Limit})
		}
		if err != nil {
			return err
		}
	}
	for _, a := range p.agents {
		m := store.SaveConfigurationImportParams{OwnerID: o.ID, PortableID: a.ID, Kind: "agent"}
		var err error
		if !d.Ready {
			m.Draft, err = json.Marshal(a)
			m.ImportLocked = true
			m.LocalID = ids.New("draft")
		} else {
			req := registration(a, d.Me, bindings[a.ID])
			m.LocalID, err = agentregistry.ImportGeneralAgent(ctx, tx, o.TenantID, o.ID, req, a.Follows)
		}
		if err != nil {
			return err
		}
		if err = q.SaveConfigurationImport(ctx, m); err != nil {
			return err
		}
	}
	for _, r := range p.rules {
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		err = q.SaveConfigurationImport(ctx, store.SaveConfigurationImportParams{OwnerID: o.ID, PortableID: r.ID, Kind: "automation", LocalID: ids.New("draft"), ImportLocked: true, Draft: data, ListenerProvider: pgtype.Text{String: r.Provider, Valid: r.Provider != ""}})
		if err != nil {
			return err
		}
	}
	return nil
}

func registration(a agent, me store.GetAnotherMeRegistrationRow, skills []api.AgentSkillRegistration) api.TenantAgentCreateRequest {
	if a.Follows {
		a.Provider = me.LocalRuntimeType.String
		a.Model = me.RuntimeModel
		a.Effort = me.RuntimeReasoningEffort.String
	}
	provider := api.LocalRuntimeType(a.Provider)
	req := api.TenantAgentCreateRequest{Name: a.Name, Description: &a.Description, Instructions: a.Instructions, SkillBindings: &skills,
		Runtime: api.AgentRuntimeConfig{Model: a.Model, Placement: &api.AgentRuntimePlacement{Type: api.Local, ComputerId: &me.ComputerID.String, WorkspaceGrantId: &me.WorkspaceGrantID.String, RuntimeType: &provider}}}
	if a.Avatar != "" {
		req.AvatarKey = &a.Avatar
	}
	if a.Effort != "" {
		req.Runtime.ReasoningEffort = &a.Effort
	}
	return req
}
