package native

import (
	"encoding/json"
	"os"
	"strings"
)

type zcodeProviderConfigDocument struct {
	Config struct {
		ProviderConfigRules struct {
			ProviderRules []struct {
				ProviderID   string `json:"providerId"`
				ProviderName string `json:"providerName"`
				Config       struct {
					PersonalModelIDs []string `json:"personalModelIds"`
					ModelOrder       []string `json:"modelOrder"`
				} `json:"config"`
			} `json:"providerRules"`
		} `json:"providerConfigRules"`
		ModelConfigRules struct {
			ProviderModelRules []struct {
				ProviderID string `json:"providerId"`
				ModelID    string `json:"modelId"`
				Config     struct {
					Properties struct {
						ContextWindow int `json:"contextWindow"`
					} `json:"properties"`
					OptionSpecs struct {
						ReasoningLevel struct {
							Values []string `json:"values"`
						} `json:"reasoningLevel"`
					} `json:"optionSpecs"`
				} `json:"config"`
			} `json:"providerModelRules"`
		} `json:"modelConfigRules"`
	} `json:"config"`
}

// zcodeCatalogWithProviderConfig keeps the live session catalog and adds every
// personal provider/model declared in ZCode's private provider configuration.
// The live snapshot only exposes the active provider, so without this merge a
// perfectly configured Stepfun, SiliconFlow, or other route is invisible to
// Linger and Agent Service rejects it as model_not_offered.
func zcodeCatalogWithProviderConfig(snapshot *zcodeSnapshot, configPath string) ModelList {
	base := zcodeCatalog(snapshot)
	content, err := os.ReadFile(configPath)
	if err != nil {
		return base
	}
	var document zcodeProviderConfigDocument
	if json.Unmarshal(content, &document) != nil {
		return base
	}
	contextWindows := make(map[string]int)
	for _, rule := range document.Config.ModelConfigRules.ProviderModelRules {
		contextWindows[rule.ProviderID+"\x00"+rule.ModelID] = rule.Config.Properties.ContextWindow
	}
	models := append([]ModelOption(nil), base.Models...)
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		seen[model.ID] = true
	}
	for _, provider := range document.Config.ProviderConfigRules.ProviderRules {
		if !validCatalogToken(provider.ProviderID) {
			continue
		}
		ids := append([]string(nil), provider.Config.ModelOrder...)
		seenIDs := make(map[string]bool, len(ids))
		for _, id := range ids {
			seenIDs[id] = true
		}
		for _, id := range provider.Config.PersonalModelIDs {
			if !seenIDs[id] {
				ids = append(ids, id)
				seenIDs[id] = true
			}
		}
		for _, modelID := range ids {
			if !validCatalogToken(modelID) {
				continue
			}
			id := provider.ProviderID + "/" + modelID
			if seen[id] {
				continue
			}
			seen[id] = true
			option := ModelOption{
				ID: id, Label: modelID, Provider: provider.ProviderID,
				ContextWindow: contextWindows[provider.ProviderID+"\x00"+modelID],
				Resolved:      modelID,
			}
			if values := document.reasoningValues(provider.ProviderID, modelID); len(values) > 0 {
				var efforts effortCatalog
				for _, value := range values {
					if token := zcodeReasoningToken(value); token != "" {
						efforts.add(token, value)
					}
				}
				defaultEffort := ""
				if efforts.support("max") != nil {
					defaultEffort = "max"
				}
				option.Effort = efforts.support(defaultEffort)
			}
			models = append(models, option)
		}
	}
	if len(models) > 0 {
		hasDefault := false
		for _, model := range models {
			hasDefault = hasDefault || model.Default
		}
		if !hasDefault {
			models[0].Default = true
		}
	}
	return ModelList{Models: models}
}

func (d *zcodeProviderConfigDocument) reasoningValues(providerID, modelID string) []string {
	for _, rule := range d.Config.ModelConfigRules.ProviderModelRules {
		if rule.ProviderID == providerID && rule.ModelID == modelID {
			return rule.Config.OptionSpecs.ReasoningLevel.Values
		}
	}
	return nil
}

// zcodeReasoningToken normalizes the localized labels used by personal
// provider model rules to Linger's stable ASCII effort tokens.
func zcodeReasoningToken(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "\u4f4e", "low":
		return "low"
	case "\u4e2d", "medium":
		return "medium"
	case "\u9ad8", "high":
		return "high"
	case "\u8f83\u9ad8", "xhigh", "extra high":
		return "xhigh"
	case "\u6700\u9ad8", "max":
		return "max"
	case "\u5173\u95ed", "\u7981\u7528", "off", "disabled", "none":
		return "off"
	default:
		return ""
	}
}

// zcodeReasoningLevel maps a stable Linger effort token back to the exact
// value expected by the selected ZCode model. Models without a localized
// values list keep the token unchanged.
func zcodeDefaultReasoningLevel(selector, configPath string) string {
	selection := zcodeSelection(selector)
	if selection == nil || configPath == "" {
		return ""
	}
	content, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	var document zcodeProviderConfigDocument
	if json.Unmarshal(content, &document) != nil {
		return ""
	}
	values := document.reasoningValues(selection.ProviderID, selection.ModelID)
	for _, value := range values {
		if zcodeReasoningToken(value) == "max" {
			return "max"
		}
	}
	for _, value := range values {
		if token := zcodeReasoningToken(value); token != "" {
			return token
		}
	}
	return ""
}

func zcodeReasoningLevel(selector, effort, configPath string) string {
	selection := zcodeSelection(selector)
	if selection == nil || configPath == "" {
		return effort
	}
	content, err := os.ReadFile(configPath)
	if err != nil {
		return effort
	}
	var document zcodeProviderConfigDocument
	if json.Unmarshal(content, &document) != nil {
		return effort
	}
	for _, value := range document.reasoningValues(selection.ProviderID, selection.ModelID) {
		if zcodeReasoningToken(value) == effort {
			return value
		}
	}
	return effort
}
