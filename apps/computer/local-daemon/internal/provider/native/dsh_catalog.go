package native

import (
	"encoding/json"
	"strings"
)

// dshConfigOption is the standard ACP config-option shape emitted by DSH.
// DSH 0.2.2 model values are JSON pairs such as
// ["deepseek-official","deepseek-v4-flash"], grouped by provider.
type dshConfigOption struct {
	ID           string            `json:"id"`
	Category     string            `json:"category"`
	CurrentValue string            `json:"currentValue"`
	Options      []dshConfigChoice `json:"options"`
}

type dshConfigChoice struct {
	Value       string            `json:"value"`
	Name        string            `json:"name"`
	Group       string            `json:"group"`
	Description string            `json:"description"`
	Options     []dshConfigChoice `json:"options"`
}

func dshCatalog(options []dshConfigOption) ModelList {
	var catalog catalogModels
	for _, option := range options {
		if option.ID != "model" && option.Category != "model" {
			continue
		}
		for _, choice := range option.Options {
			catalog.addDSHChoice(choice, option.CurrentValue)
		}
		if !catalog.hasModel(option.CurrentValue) {
			catalog.addDSHModel(option.CurrentValue, "", true)
		}
	}
	if len(catalog.models) == 0 {
		return ModelList{}
	}
	var efforts effortCatalog
	for _, option := range options {
		if option.ID != "reasoning_effort" && option.Category != "thought_level" {
			continue
		}
		for _, choice := range option.Options {
			efforts.add(choice.Value, choice.Description)
		}
		if current := option.CurrentValue; current != "" {
			efforts.add(current, "")
		}
	}
	support := efforts.support(dshDefaultEffort(options))
	for index := range catalog.models {
		catalog.models[index].Provider = "dsh"
		catalog.models[index].Effort = support
	}
	return catalog.list()
}

func (c *catalogModels) hasModel(value string) bool {
	if _, _, ok := decodeDSHModelValue(value); !ok || c.seen == nil {
		return false
	}
	return c.seen[value]
}

func (c *catalogModels) addDSHChoice(choice dshConfigChoice, currentValue string) {
	if len(choice.Options) == 0 {
		c.addDSHModel(choice.Value, choice.Name, choice.Value == currentValue)
		return
	}
	for _, nested := range choice.Options {
		c.addDSHChoice(nested, currentValue)
	}
}

func (c *catalogModels) addDSHModel(value, name string, current bool) {
	provider, model, ok := decodeDSHModelValue(value)
	if !ok {
		return
	}
	label := name
	if label == "" {
		label = model
	}
	// Keep the opaque ACP selector as the id so model selection round-trips.
	c.add(ModelOption{ID: value, Label: label, Provider: provider, Default: current, Resolved: model})
}

func dshConfigValue(options []dshConfigOption, id string) string {
	for _, option := range options {
		if option.ID == id || option.Category == id {
			return option.CurrentValue
		}
	}
	return ""
}

func dshDefaultEffort(options []dshConfigOption) string {
	for _, option := range options {
		if option.ID == "reasoning_effort" || option.Category == "thought_level" {
			return option.CurrentValue
		}
	}
	return ""
}

func decodeDSHModelValue(value string) (string, string, bool) {
	var pair []string
	if json.Unmarshal([]byte(value), &pair) == nil && len(pair) == 2 {
		provider := strings.TrimSpace(pair[0])
		model := strings.TrimSpace(pair[1])
		if provider != "" && model != "" {
			return provider, model, true
		}
	}
	provider, model, ok := strings.Cut(value, "/")
	provider, model = strings.TrimSpace(provider), strings.TrimSpace(model)
	return provider, model, ok && provider != "" && model != ""
}
