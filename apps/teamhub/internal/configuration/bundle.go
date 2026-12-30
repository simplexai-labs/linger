// Package configuration transfers owner-approved definitions without machine bindings.
package configuration

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/proactive"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/reminder"
	voicesettings "github.com/simplexai-labs/linger/apps/teamhub/internal/voice"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/websearch"
	"gopkg.in/yaml.v3"
)

const (
	version  = 1
	maxBytes = 8 << 20
	maxFiles = 4096
)

var (
	// ErrInvalid hides parser details, which can include the rejected input.
	ErrInvalid = errors.New("invalid configuration bundle")
	// ErrSecret indicates that a field may contain credentials or machine-local data.
	ErrSecret = errors.New("sensitive configuration field")
	sensitive = regexp.MustCompile(`(?i)(\b(sk-[a-z0-9_-]{6,}|gh[pousr]_[a-z0-9_]{6,}|github_pat_|AKIA[A-Z0-9]{12,}|ASIA[A-Z0-9]{12,}|AIza[a-z0-9_-]{20,}|xox[baprs]-|bearer\s+[a-z0-9._~+/-]{16,}|eyJ[\w-]+\.[\w-]+\.[\w-]+)|-----BEGIN [^-]*PRIVATE KEY-----|(?:api[_-]?key|password|access[_-]?token|client[_-]?secret|cookie)["']?\s*[:=]\s*["']?\S+|(?:^|[\s"'])(?:[A-Z]:[\\/]+Users[\\/]+|/(?:Users|home|root)/)|\b(?:external_connection|computer|workspace_grant|actor|room|tracking_item)_[a-f0-9]{16,})`)
	exportID  = regexp.MustCompile(`^[a-f0-9]{24}$`)
	figure    = regexp.MustCompile(`^figure:(note|beat|band)_(0[1-9]|1[0-9]|2[0-7]):[0-9a-fA-F]{6}$`)
	token     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:+@-]*(/[A-Za-z0-9][A-Za-z0-9_.:+@-]*)*$`)
	// A closed lowercase ASCII grammar rejects every case and Unicode alias.
	allowedPath = regexp.MustCompile(`^(manifest\.yaml|settings\.yaml|agents/a_[a-f0-9]{20}/(agent\.yaml|instructions\.md)|automations/r_[a-f0-9]{20}/(rule\.yaml|instruction\.md))$`)
)

// SensitiveField identifies a portable field without retaining its contents.
type SensitiveField string

func (SensitiveField) Error() string { return ErrSecret.Error() }
func (SensitiveField) Unwrap() error { return ErrSecret }

type settings struct {
	GenerationLanguage string  `yaml:"generation_language,omitempty"`
	Voice              *voice  `yaml:"voice,omitempty"`
	Search             *search `yaml:"web_search,omitempty"`
}
type voice struct {
	Language       string `yaml:"language"`
	ShowReadButton bool   `yaml:"show_read_button"`
	AutoReadReply  bool   `yaml:"auto_read_reply"`
	Volume         int32  `yaml:"volume"`
}
type search struct {
	Enabled     bool     `yaml:"enabled"`
	Sources     []string `yaml:"sources"`
	FreeSources []string `yaml:"free_sources"`
	Limit       int32    `yaml:"result_limit"`
}
type skill struct {
	ID      string `yaml:"skill_id"`
	Version string `yaml:"version"`
}
type agent struct {
	ID           string  `yaml:"portable_id"`
	Name         string  `yaml:"display_name"`
	Description  string  `yaml:"description"`
	Instructions string  `yaml:"-"`
	Type         string  `yaml:"agent_type"`
	Avatar       string  `yaml:"avatar_key,omitempty"`
	Skills       []skill `yaml:"skills,omitempty"`
	Follows      bool    `yaml:"follows_another_me_runtime"`
	Provider     string  `yaml:"provider,omitempty"`
	Model        string  `yaml:"model,omitempty"`
	Effort       string  `yaml:"reasoning_effort,omitempty"`
}
type rule struct {
	ID          string            `yaml:"portable_id"`
	Name        string            `yaml:"name"`
	Instruction string            `yaml:"-"`
	Target      string            `yaml:"agent_target,omitempty"`
	Cadence     *reminder.Cadence `yaml:"schedule,omitempty"`
	Provider    string            `yaml:"listener_provider,omitempty"`
}
type snapshot struct {
	Settings settings
	Agents   map[string]agent
	Rules    map[string]rule
}

func empty() snapshot { return snapshot{Agents: map[string]agent{}, Rules: map[string]rule{}} }

type entry struct {
	Path   string `yaml:"path"`
	Size   int    `yaml:"size"`
	SHA256 string `yaml:"sha256"`
}
type manifest struct {
	Version       int      `yaml:"format_version"`
	Compatibility [2]int   `yaml:"compatible_versions"`
	ID            string   `yaml:"export_id"`
	Agents        int      `yaml:"agent_count"`
	Rules         int      `yaml:"automation_count"`
	Files         []entry  `yaml:"files"`
	Excluded      []string `yaml:"excluded_categories"`
	Reauthorize   []string `yaml:"reauthorize_required"`
	Redownload    []string `yaml:"redownload_required"`
}

func hash(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

func fingerprint(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return hash(b)
}

func requirements(s snapshot) ([]string, []string) {
	auth := []string{"login"}
	models := []string{}
	for _, r := range s.Rules {
		if r.Provider != "" {
			auth = append(auth, r.Provider)
		}
	}
	for _, a := range s.Agents {
		if !a.Follows {
			models = append(models, a.Provider+"/"+a.Model)
		}
	}
	slices.Sort(auth)
	slices.Sort(models)
	return slices.Compact(auth), slices.Compact(models)
}

type files map[string][]byte

func describe(s snapshot, f files) manifest {
	auth, models := requirements(s)
	m := manifest{Version: version, Compatibility: [2]int{version, version}, Agents: len(s.Agents), Rules: len(s.Rules),
		Excluded:    []string{"conversations", "forks", "side_chats", "wiki", "memory", "work_items", "attachments", "uploads", "execution_history", "secrets", "oauth", "sessions", "cookies", "device_credentials", "computers", "workspaces", "delivery_state"},
		Reauthorize: auth, Redownload: models}
	for _, p := range slices.Sorted(maps.Keys(f)) {
		if p != "manifest.yaml" {
			m.Files = append(m.Files, entry{p, len(f[p]), hash(f[p])})
		}
	}
	m.ID = fingerprint(m.Files)[:24]
	return m
}

func encode(s snapshot) (files, error) {
	if err := validate(s); err != nil {
		return nil, err
	}
	f := files{}
	var err error
	put := func(p string, v any) {
		if err == nil {
			f[p], err = yaml.Marshal(v)
		}
	}
	put("settings.yaml", s.Settings)
	for id, a := range s.Agents {
		dir := "agents/" + id + "/"
		put(dir+"agent.yaml", a)
		f[dir+"instructions.md"] = []byte(a.Instructions)
	}
	for id, r := range s.Rules {
		dir := "automations/" + id + "/"
		put(dir+"rule.yaml", r)
		f[dir+"instruction.md"] = []byte(r.Instruction)
	}
	put("manifest.yaml", describe(s, f))
	if err != nil {
		return nil, ErrInvalid
	}
	if _, err := decode(f); err != nil {
		return nil, err
	}
	return f, nil
}

func strict(data []byte, v any) bool {
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	// Disallow aliases, merge keys, null fields and non-standard tags.
	var root yaml.Node
	if yaml.Unmarshal(data, &root) != nil || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return false
	}
	var safe func(*yaml.Node) bool
	safe = func(n *yaml.Node) bool {
		if n.Anchor != "" || n.Kind == yaml.AliasNode || !slices.Contains([]string{"!!map", "!!seq", "!!str", "!!bool", "!!int", "!!timestamp"}, n.Tag) {
			return false
		}
		for _, c := range n.Content {
			if !safe(c) {
				return false
			}
		}
		return true
	}
	return safe(root.Content[0]) && d.Decode(v) == nil && errors.Is(d.Decode(new(yaml.Node)), io.EOF)
}

func decode(f files) (snapshot, error) {
	s := empty()
	var m manifest
	if len(f) > maxFiles || !strict(f["manifest.yaml"], &m) || m.Version != version || !strict(f["settings.yaml"], &s.Settings) {
		return s, ErrInvalid
	}
	total := 0
	for path, data := range f {
		total += len(data)
		if total > maxBytes || !allowedPath.MatchString(path) || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return s, ErrInvalid
		}
		if sensitive.Match(data) {
			return s, SensitiveField(path)
		}
		if dir, _, ok := strings.Cut(path, "/"); ok && strings.HasSuffix(path, ".yaml") {
			id := strings.Split(path, "/")[1]
			if dir == "agents" {
				var a agent
				if !strict(data, &a) || a.ID != id {
					return s, ErrInvalid
				}
				a.Instructions = string(f["agents/"+id+"/instructions.md"])
				s.Agents[id] = a
			} else {
				var r rule
				if !strict(data, &r) || r.ID != id {
					return s, ErrInvalid
				}
				r.Instruction = string(f["automations/"+id+"/instruction.md"])
				s.Rules[id] = r
			}
		}
	}
	// A reviewed copy can retain the source export ID after the owner
	// updates individual sizes and hashes. The preview binds the entire ZIP.
	expected := describe(s, f)
	expected.ID = m.ID
	if len(f) != 2+2*(len(s.Agents)+len(s.Rules)) || !exportID.MatchString(m.ID) || !reflect.DeepEqual(m, expected) {
		return s, ErrInvalid
	}
	return s, validate(s)
}

func validate(s snapshot) error {
	for id, a := range s.Agents {
		if sensitive.MatchString(a.Instructions) {
			return SensitiveField("agents/" + id + "/instructions.md")
		}
		if sensitive.MatchString(a.Name) {
			return SensitiveField("agents/" + id + "/agent.yaml.display_name")
		}
		if sensitive.MatchString(a.Description) {
			return SensitiveField("agents/" + id + "/agent.yaml.description")
		}
	}
	for id, r := range s.Rules {
		if sensitive.MatchString(r.Instruction) {
			return SensitiveField("automations/" + id + "/instruction.md")
		}
		if sensitive.MatchString(r.Name) {
			return SensitiveField("automations/" + id + "/rule.yaml.name")
		}
	}
	// Check decoded metadata as well, including escaped YAML scalars.
	b, err := json.Marshal(s)
	if err != nil {
		return ErrInvalid
	}
	if sensitive.Match(b) {
		return SensitiveField("configuration")
	}
	if !slices.Contains([]string{"", "en", "zh-CN"}, s.Settings.GenerationLanguage) {
		return ErrInvalid
	}
	if v := s.Settings.Voice; v != nil && (!voicesettings.ValidLanguage(v.Language) || v.Volume < 0 || v.Volume > 100) {
		return ErrInvalid
	}
	if w := s.Settings.Search; w != nil {
		limit := int(w.Limit)
		clean, err := websearch.ApplyLocalSearchPatch(websearch.LocalSearchConfig{}, websearch.LocalSearchPatch{Sources: &w.Sources, FreeSources: &w.FreeSources, Limit: &limit})
		if err != nil || w.FreeSources == nil || !slices.Equal(clean.Sources, w.Sources) || !slices.Equal(clean.FreeSources, w.FreeSources) {
			return ErrInvalid
		}
	}
	validText := func(s string, n int) bool {
		return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= n && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
	}
	for _, a := range s.Agents {
		if a.Type != "general" || !validText(a.Name, 120) || !validText(a.Instructions, 50000) || utf8.RuneCountInString(a.Description) > 1000 || a.Avatar != "" && !figure.MatchString(a.Avatar) || len(a.Skills) > 100 {
			return ErrInvalid
		}
		if a.Follows {
			if a.Provider != "" || a.Model != "" || a.Effort != "" {
				return ErrInvalid
			}
		} else if !slices.Contains([]string{"codex", "claude", "pi", "antigravity", "acp"}, a.Provider) || len(a.Model) > 120 || !token.MatchString(a.Model) || a.Effort != "" && !agentregistry.IsValidReasoningEffortToken(a.Effort) {
			return ErrInvalid
		}
		seen := map[string]bool{}
		for _, k := range a.Skills {
			if !token.MatchString(k.ID) || len(k.ID) > 128 || !agentregistry.SkillManifestVersionPattern.MatchString(k.Version) || seen[k.ID] {
				return ErrInvalid
			}
			seen[k.ID] = true
		}
	}
	for _, r := range s.Rules {
		if !validText(r.Name, 120) || !validText(r.Instruction, 50000) || r.Target != "" && r.Target != "another_me" && s.Agents[r.Target].ID == "" {
			return ErrInvalid
		}
		if r.Cadence == nil {
			if !proactive.IsListenerProvider(r.Provider) || r.Target != "another_me" {
				return ErrInvalid
			}
		} else if _, err := reminder.ValidateCadenceInput(*r.Cadence); err != nil || r.Provider != "" {
			return ErrInvalid
		}
	}
	return nil
}

func archive(f files) ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, path := range slices.Sorted(maps.Keys(f)) {
		h := &zip.FileHeader{Name: path, Method: zip.Deflate}
		h.SetMode(0600)
		out, err := w.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err = out.Write(f[path]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > maxBytes {
		return nil, ErrInvalid
	}
	return buf.Bytes(), nil
}

func unpack(b []byte) (snapshot, error) {
	if len(b) > maxBytes {
		return snapshot{}, ErrInvalid
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(z.File) > maxFiles || z.Comment != "" {
		return snapshot{}, ErrInvalid
	}
	f := files{}
	left := int64(maxBytes)
	for _, file := range z.File {
		if _, dup := f[file.Name]; dup || !allowedPath.MatchString(file.Name) || !file.Mode().IsRegular() || len(file.Extra) > 0 || file.Comment != "" || file.UncompressedSize64 > uint64(left) {
			return snapshot{}, ErrInvalid
		}
		r, err := file.Open()
		if err != nil {
			return snapshot{}, ErrInvalid
		}
		data, err := io.ReadAll(io.LimitReader(r, left+1))
		_ = r.Close()
		if err != nil || int64(len(data)) > left {
			return snapshot{}, ErrInvalid
		}
		left -= int64(len(data))
		f[file.Name] = data
	}
	return decode(f)
}
