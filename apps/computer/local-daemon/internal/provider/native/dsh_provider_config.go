package native

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

const (
	dshPiAIProviderName = "@deepseek-ai/dsh-llm-pi-ai"
	dshPiAIPluginID     = "llm-pi-ai"
)

// DSHProviderModel describes one configured model on a pi-ai provider route.
type DSHProviderModel struct {
	Provider         string
	Model            string
	ContextWindow    int
	MaxTokens        int
	ReasoningEfforts []string
}

// MergeDSHProviderPatch overlays only config.providers from the pi-ai plugin
// entries in provider onto base. A same-named route is replaced wholesale,
// matching DSH's whole-entry config replacement semantics; unrelated entries
// and the source entry's other config fields are never inherited.
func MergeDSHProviderPatch(base, provider []byte) ([]byte, error) {
	baseEntries, err := decodeDSHPatch(base)
	if err != nil {
		return nil, fmt.Errorf("base DSH patch: %w", err)
	}
	providerEntries, err := decodeDSHPatch(provider)
	if err != nil {
		return nil, fmt.Errorf("provider DSH patch: %w", err)
	}

	routes := make(map[string]*yaml.Node)
	var routeOrder []string
	for _, entry := range providerEntries {
		if !isDSHPiAIEntry(entry) {
			continue
		}
		providers := dshEntryMappingValue(entry, "config", "providers")
		if providers == nil {
			continue
		}
		if providers.Kind != yaml.MappingNode {
			return nil, errors.New("provider DSH patch config.providers must be a mapping")
		}
		seen := make(map[string]struct{}, len(providers.Content)/2)
		for i := 0; i < len(providers.Content); i += 2 {
			name := providers.Content[i].Value
			if _, exists := seen[name]; exists {
				// Provider names need not be safe to echo: they may be secret values.
				return nil, errors.New("provider DSH patch has a duplicate provider")
			}
			seen[name] = struct{}{}
			if _, exists := routes[name]; !exists {
				routeOrder = append(routeOrder, name)
			}
			routes[name] = providers.Content[i+1]
		}
	}
	if len(routes) == 0 {
		// Preserve comments, formatting, and every base byte on the no-op path.
		return base, nil
	}

	merged := make([]*yaml.Node, len(baseEntries))
	copy(merged, baseEntries)
	foundPlugin := false
	for _, entry := range merged {
		if !isDSHPiAIEntry(entry) {
			continue
		}
		foundPlugin = true
		config := dshEntryMapping(entry, "config")
		if config == nil {
			return nil, errors.New("base DSH patch pi-ai config must be a mapping")
		}
		providers := dshMappingValue(config, "providers")
		if providers == nil {
			providers = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			appendDSHMappingValue(config, "providers", providers)
		} else if providers.Kind != yaml.MappingNode {
			return nil, errors.New("base DSH patch config.providers must be a mapping")
		}
		mergeDSHProviderRoutes(providers, routes, routeOrder)
	}
	if !foundPlugin {
		merged = append(merged, newDSHPiAIEntry(routes, routeOrder))
	}

	output, err := marshalDSHPatch(merged)
	if err != nil {
		return nil, fmt.Errorf("encode merged DSH patch: %w", err)
	}
	return output, nil
}

// DSHProviderModels reads explicit model lists from every pi-ai plugin entry,
// preserving route and model order. Providers without a models list are omitted.
func DSHProviderModels(patch []byte) ([]DSHProviderModel, error) {
	entries, err := decodeDSHPatch(patch)
	if err != nil {
		return nil, err
	}
	var models []DSHProviderModel
	for _, entry := range entries {
		if !isDSHPiAIEntry(entry) {
			continue
		}
		providers := dshEntryMappingValue(entry, "config", "providers")
		if providers == nil || providers.Kind != yaml.MappingNode {
			continue
		}
		seenProviders := make(map[string]struct{}, len(providers.Content)/2)
		for i := 0; i < len(providers.Content); i += 2 {
			providerName := providers.Content[i].Value
			if _, exists := seenProviders[providerName]; exists {
				return nil, errors.New("DSH patch has a duplicate provider")
			}
			seenProviders[providerName] = struct{}{}
			modelList := dshMappingValue(providers.Content[i+1], "models")
			if modelList == nil || modelList.Kind != yaml.SequenceNode {
				continue
			}
			for _, modelNode := range modelList.Content {
				model := DSHProviderModel{Provider: providerName}
				if id := dshMappingValue(modelNode, "id"); id != nil && id.Kind == yaml.ScalarNode && id.Tag == "!!str" {
					model.Model = id.Value
				}
				if model.Model == "" {
					// Model IDs are user data and must not be copied into errors.
					return nil, errors.New("DSH provider model is missing a string id")
				}
				if err := dshOptionalInt(modelNode, "contextWindow", &model.ContextWindow); err != nil {
					return nil, err
				}
				if err := dshOptionalInt(modelNode, "maxTokens", &model.MaxTokens); err != nil {
					return nil, err
				}
				if efforts := dshMappingValue(modelNode, "reasoningEfforts"); efforts != nil && !(efforts.Kind == yaml.ScalarNode && efforts.Tag == "!!null") {
					if efforts.Kind != yaml.MappingNode {
						return nil, errors.New("DSH provider model reasoningEfforts must be a mapping")
					}
					for j := 0; j < len(efforts.Content); j += 2 {
						model.ReasoningEfforts = append(model.ReasoningEfforts, efforts.Content[j].Value)
					}
				}
				models = append(models, model)
			}
		}
	}
	return models, nil
}

// DSHProviderCredentialRefs returns unique apiKeyEnv references in source order.
// Validation accepts POSIX environment variable identifiers only; credential
// values are never read, resolved, or included in errors.
func DSHProviderCredentialRefs(patch []byte) ([]string, error) {
	entries, err := decodeDSHPatch(patch)
	if err != nil {
		return nil, err
	}
	var refs []string
	seen := make(map[string]struct{})
	for _, entry := range entries {
		if !isDSHPiAIEntry(entry) {
			continue
		}
		providers := dshEntryMappingValue(entry, "config", "providers")
		if providers == nil || providers.Kind != yaml.MappingNode {
			continue
		}
		seenProviders := make(map[string]struct{}, len(providers.Content)/2)
		for i := 0; i < len(providers.Content); i += 2 {
			if _, exists := seenProviders[providers.Content[i].Value]; exists {
				return nil, errors.New("DSH patch has a duplicate provider")
			}
			seenProviders[providers.Content[i].Value] = struct{}{}
			ref := dshMappingValue(providers.Content[i+1], "apiKeyEnv")
			if ref == nil || ref.Kind != yaml.ScalarNode || ref.Tag == "!!null" || ref.Value == "" {
				continue
			}
			if ref.Tag != "!!str" {
				return nil, errors.New("DSH provider apiKeyEnv must be a string")
			}
			if !dshEnvironmentIdentifier(ref.Value) {
				return nil, errors.New("DSH provider apiKeyEnv must be a POSIX environment variable identifier")
			}
			if _, exists := seen[ref.Value]; !exists {
				seen[ref.Value] = struct{}{}
				refs = append(refs, ref.Value)
			}
		}
	}
	return refs, nil
}

func decodeDSHPatch(patch []byte) ([]*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(patch))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		// yaml.v3 errors can quote offending source values, which may be secrets.
		return nil, errors.New("DSH patch must be valid YAML")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return nil, errors.New("DSH patch must contain exactly one YAML document")
	} else if !errors.Is(err, io.EOF) {
		return nil, errors.New("DSH patch must be valid YAML")
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.SequenceNode {
		return nil, errors.New("DSH patch must be a top-level array")
	}
	entries := document.Content[0].Content
	for _, entry := range entries {
		if err := validateDSHMappingKeys(entry); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// yaml.Node preserves duplicate keys for validation, so inspect mappings
// explicitly before any helper reads the first occurrence. Values are never
// included in errors because they may contain credentials.
func validateDSHMappingKeys(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.MappingNode {
		seen := make(map[string]struct{}, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i].Value
			if _, exists := seen[key]; exists {
				return errors.New("DSH patch contains a duplicate mapping key")
			}
			seen[key] = struct{}{}
		}
	}
	for _, child := range node.Content {
		if err := validateDSHMappingKeys(child); err != nil {
			return err
		}
	}
	return nil
}

func marshalDSHPatch(entries []*yaml.Node) ([]byte, error) {
	document := &yaml.Node{
		Kind: yaml.DocumentNode,
		Content: []*yaml.Node{{
			Kind:  yaml.SequenceNode,
			Tag:   "!!seq",
			Style: yaml.FlowStyle,
		}},
	}
	document.Content[0].Content = entries
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(document); err != nil {
		return nil, errors.New("could not serialize DSH patch")
	}
	if err := encoder.Close(); err != nil {
		return nil, errors.New("could not serialize DSH patch")
	}
	return buffer.Bytes(), nil
}

func isDSHPiAIEntry(entry *yaml.Node) bool {
	if entry == nil || entry.Kind != yaml.MappingNode {
		return false
	}
	if name := dshMappingValue(entry, "name"); name != nil && name.Kind == yaml.ScalarNode && name.Value == dshPiAIProviderName {
		return true
	}
	id := dshMappingValue(entry, "id")
	return id != nil && id.Kind == yaml.ScalarNode && id.Value == dshPiAIPluginID
}

func dshEntryMapping(entry *yaml.Node, key string) *yaml.Node {
	value := dshMappingValue(entry, key)
	if value == nil {
		value = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendDSHMappingValue(entry, key, value)
	} else if value.Kind != yaml.MappingNode {
		return nil
	}
	return value
}

func dshEntryMappingValue(entry *yaml.Node, keys ...string) *yaml.Node {
	value := entry
	for _, key := range keys {
		value = dshMappingValue(value, key)
		if value == nil {
			return nil
		}
	}
	return value
}

func dshMappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func appendDSHMappingValue(mapping *yaml.Node, key string, value *yaml.Node) {
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		value,
	)
}

func mergeDSHProviderRoutes(base *yaml.Node, source map[string]*yaml.Node, order []string) {
	positions := make(map[string]int, len(base.Content)/2)
	for i := 0; i < len(base.Content); i += 2 {
		positions[base.Content[i].Value] = i
	}
	for _, name := range order {
		route := source[name]
		if position, exists := positions[name]; exists {
			base.Content[position+1] = route
			continue
		}
		positions[name] = len(base.Content)
		base.Content = append(base.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name},
			route,
		)
	}
}

func newDSHPiAIEntry(routes map[string]*yaml.Node, order []string) *yaml.Node {
	providers := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	mergeDSHProviderRoutes(providers, routes, order)
	entry := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendDSHMappingValue(entry, "id", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: dshPiAIPluginID})
	appendDSHMappingValue(entry, "name", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: dshPiAIProviderName})
	config := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendDSHMappingValue(entry, "config", config)
	appendDSHMappingValue(config, "providers", providers)
	return entry
}

func dshOptionalInt(mapping *yaml.Node, key string, target *int) error {
	value := dshMappingValue(mapping, key)
	if value == nil || (value.Kind == yaml.ScalarNode && value.Tag == "!!null") {
		return nil
	}
	if value.Kind != yaml.ScalarNode || (value.Tag != "!!int" && value.Tag != "!!float") {
		return fmt.Errorf("DSH provider model %s must be numeric", key)
	}
	var parsed int
	var err error
	if value.Tag == "!!float" {
		var number float64
		number, err = strconv.ParseFloat(value.Value, 64)
		if err == nil {
			parsed = int(number)
			if number != float64(parsed) {
				return fmt.Errorf("DSH provider model %s must be an integer", key)
			}
		}
	} else {
		parsed, err = strconv.Atoi(value.Value)
	}
	if err != nil || parsed < 0 {
		return fmt.Errorf("DSH provider model %s must be a non-negative integer", key)
	}
	*target = parsed
	return nil
}

var dshEnvironmentIdentifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func dshEnvironmentIdentifier(value string) bool {
	return dshEnvironmentIdentifierPattern.MatchString(value)
}
