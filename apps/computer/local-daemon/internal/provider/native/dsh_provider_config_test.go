package native

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const dshProviderBaseFixture = `# Base overlay must keep its order and unrelated values.
- id: agent-default-model
  name: '@deepseek-ai/dsh-agent-default-model'
  config:
    model: base-model
- name: '@deepseek-ai/dsh-llm-pi-ai'
  config:
    providers:
      localmodels:
        apiKeyEnv: FIXTURE_LOCAL_KEY
        baseURL: http://127.0.0.1:9999/v1
        models:
          - id: local-model
            contextWindow: 8192
            maxTokens: 1024
      stepfun:
        apiKeyEnv: FIXTURE_STEPFUN_KEY
        models:
          - id: base-step-model
    retryPolicy:
      mode: normal
      maxRetries: 2
- id: acp
  config:
    transport: stdio
- id: permission
  config:
    mode: workspace-write
- id: ui
  config:
    theme: fixture-dark
`

const dshProviderSourceFixture = `- id: agent-default-model
  name: '@deepseek-ai/dsh-agent-default-model'
  config:
    model: source-model-must-not-be-inherited
- name: '@deepseek-ai/dsh-llm-pi-ai'
  config:
    providers:
      stepfun:
        apiKeyEnv: FIXTURE_STEPFUN_KEY
        baseURL: https://stepfun.fixture.invalid/v1
        models:
          - id: source-step-model
            contextWindow: 64000
            maxTokens: 8192
            reasoningEfforts:
              off:
              high: high
      qiniuyun:
        apiKeyEnv: FIXTURE_QINIUYUN_KEY
        models:
          - id: qiniu-model
            contextWindow: 32000
            maxTokens: 4096
    retryPolicy:
      mode: never
    unrelatedSourceField: must-not-be-inherited
  unrelatedEntryField: must-not-be-inherited
- id: acp
  config:
    transport: source-must-not-be-inherited
- id: permission
  config:
    mode: source-must-not-be-inherited
- id: ui
  config:
    theme: source-must-not-be-inherited
`

func TestMergeDSHProviderPatchNoSourceProvidersReturnsBaseUnchanged(t *testing.T) {
	cases := []struct {
		name   string
		source string
	}{
		{name: "no plugin entry", source: "- id: acp\n  config: {}\n"},
		{name: "no config", source: "- name: '@deepseek-ai/dsh-llm-pi-ai'\n"},
		{name: "no providers", source: "- id: llm-pi-ai\n  config: {retryPolicy: {mode: normal}}\n"},
		{name: "empty providers", source: "- id: llm-pi-ai\n  config: {providers: {}}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := []byte(dshProviderBaseFixture)
			got, err := MergeDSHProviderPatch(base, []byte(tc.source))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, base) {
				t.Fatalf("base changed:\n%s", got)
			}
		})
	}
}

func TestMergeDSHProviderPatchCombinesLocalModelsAndSourceRoutes(t *testing.T) {
	merged, err := MergeDSHProviderPatch([]byte(dshProviderBaseFixture), []byte(dshProviderSourceFixture))
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeDSHPatchForTest(t, merged)
	if len(entries) != 5 {
		t.Fatalf("entry count = %d, want 5", len(entries))
	}
	for i, id := range []string{"agent-default-model", "", "acp", "permission", "ui"} {
		if i == 1 {
			continue
		}
		if got := dshTestMappingValue(entries[i], "id"); got == nil || got.Value != id {
			t.Fatalf("entry %d id = %#v, want %q", i, got, id)
		}
	}
	if got := dshTestPath(entries[0], "config", "model"); got != "base-model" {
		t.Fatalf("base default model = %q", got)
	}
	if got := dshTestPath(entries[2], "config", "transport"); got != "stdio" {
		t.Fatalf("base ACP transport = %q", got)
	}
	if got := dshTestPath(entries[3], "config", "mode"); got != "workspace-write" {
		t.Fatalf("base permission mode = %q", got)
	}
	if got := dshTestPath(entries[4], "config", "theme"); got != "fixture-dark" {
		t.Fatalf("base UI theme = %q", got)
	}
	providers := dshTestPathNode(entries[1], "config", "providers")
	if got := dshTestMappingKeys(providers); !reflect.DeepEqual(got, []string{"localmodels", "stepfun", "qiniuyun"}) {
		t.Fatalf("providers = %v", got)
	}
	if got := dshTestPath(dshTestProviderNode(providers, "localmodels"), "baseURL"); got != "http://127.0.0.1:9999/v1" {
		t.Fatalf("localmodels baseURL = %q", got)
	}
	stepfun := dshTestProviderNode(providers, "stepfun")
	if got := dshTestPath(stepfun, "baseURL"); got != "https://stepfun.fixture.invalid/v1" {
		t.Fatalf("source stepfun baseURL = %q", got)
	}
	if models := dshTestPathNode(stepfun, "models"); models == nil || len(models.Content) != 1 || dshTestPath(models.Content[0], "id") != "source-step-model" {
		t.Fatalf("source stepfun models were not inherited: %#v", models)
	}
	if got := dshTestPath(entries[1], "config", "retryPolicy", "mode"); got != "normal" {
		t.Fatalf("base retryPolicy mode = %q", got)
	}
	for _, inherited := range []string{"unrelatedSourceField", "unrelatedEntryField", "source-model-must-not-be-inherited", "source-must-not-be-inherited"} {
		if bytes.Contains(merged, []byte(inherited)) {
			t.Fatalf("inherited forbidden source value %q", inherited)
		}
	}
}

func TestMergeDSHProviderPatchReplacesSameNamedProviderWholesale(t *testing.T) {
	base := []byte(`- id: llm-pi-ai
  config:
    providers:
      stepfun:
        apiKeyEnv: FIXTURE_BASE_STEPFUN_KEY
        baseURL: https://base.fixture.invalid/v1
        compat:
          thinkingFormat: deepseek
        models:
          - id: base-only-model
      keep:
        apiKeyEnv: FIXTURE_KEEP_KEY
`)
	source := []byte(`- name: '@deepseek-ai/dsh-llm-pi-ai'
  config:
    providers:
      stepfun:
        apiKeyEnv: FIXTURE_SOURCE_STEPFUN_KEY
        models:
          - id: source-only-model
`)
	merged, err := MergeDSHProviderPatch(base, source)
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeDSHPatchForTest(t, merged)
	providers := dshTestPathNode(entries[0], "config", "providers")
	stepfun := dshTestProviderNode(providers, "stepfun")
	if dshTestPath(stepfun, "baseURL") != "" || dshTestPath(stepfun, "compat") != "" {
		t.Fatalf("base provider fields survived wholesale replacement: %s", merged)
	}
	if models := dshTestPathNode(stepfun, "models"); models == nil || len(models.Content) != 1 || dshTestPath(models.Content[0], "id") != "source-only-model" {
		t.Fatalf("source stepfun models were not inherited: %#v", models)
	}
	if got := dshTestPath(stepfun, "apiKeyEnv"); got != "FIXTURE_SOURCE_STEPFUN_KEY" {
		t.Fatalf("stepfun apiKeyEnv = %q", got)
	}
	if got := dshTestPath(dshTestProviderNode(providers, "keep"), "apiKeyEnv"); got != "FIXTURE_KEEP_KEY" {
		t.Fatalf("unrelated base provider apiKeyEnv = %q", got)
	}
}

func TestMergeDSHProviderPatchAppendsMissingPluginEntry(t *testing.T) {
	base := []byte("- id: acp\n  config: {transport: stdio}\n")
	source := []byte(`- id: llm-pi-ai
  config:
    providers:
      stepfun:
        apiKeyEnv: FIXTURE_STEPFUN_KEY
      qiniuyun:
        apiKeyEnv: FIXTURE_QINIUYUN_KEY
`)
	merged, err := MergeDSHProviderPatch(base, source)
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeDSHPatchForTest(t, merged)
	if len(entries) != 2 {
		t.Fatalf("entry count = %d, want 2", len(entries))
	}
	if got := dshTestPath(entries[1], "id"); got != "llm-pi-ai" {
		t.Fatalf("appended id = %q", got)
	}
	if got := dshTestPath(entries[1], "name"); got != dshPiAIProviderName {
		t.Fatalf("appended name = %q", got)
	}
	providers := dshTestPathNode(entries[1], "config", "providers")
	if got := dshTestMappingKeys(providers); !reflect.DeepEqual(got, []string{"stepfun", "qiniuyun"}) {
		t.Fatalf("providers = %v", got)
	}
}

func TestMergeDSHProviderPatchUsesIDWhenNameDiffers(t *testing.T) {
	base := []byte(`- name: other-entry
  id: llm-pi-ai
  config:
    providers:
      keep: {}
`)
	source := []byte(`- name: other-source-entry
  id: llm-pi-ai
  config:
    providers:
      added: {}
`)
	merged, err := MergeDSHProviderPatch(base, source)
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeDSHPatchForTest(t, merged)
	if len(entries) != 1 {
		t.Fatalf("entry count = %d, want 1", len(entries))
	}
	if got := dshTestMappingKeys(dshTestPathNode(entries[0], "config", "providers")); !reflect.DeepEqual(got, []string{"keep", "added"}) {
		t.Fatalf("providers = %v", got)
	}
}

func TestMergeDSHProviderPatchPreservesSourceProviderOrderAcrossEntries(t *testing.T) {
	source := []byte(`- name: '@deepseek-ai/dsh-llm-pi-ai'
  config:
    providers:
      zeta: {}
      alpha: {}
- id: llm-pi-ai
  config:
    providers:
      beta: {}
      zeta:
        replaced: true
`)
	merged, err := MergeDSHProviderPatch([]byte("[]\n"), source)
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeDSHPatchForTest(t, merged)
	providers := dshTestPathNode(entries[0], "config", "providers")
	if got := dshTestMappingKeys(providers); !reflect.DeepEqual(got, []string{"zeta", "alpha", "beta"}) {
		t.Fatalf("providers = %v", got)
	}
}

func TestMergeDSHProviderPatchRejectsInvalidInputWithoutEchoingValues(t *testing.T) {
	cases := []struct {
		name   string
		base   string
		source string
		want   string
	}{
		{name: "malformed base", base: "- id: [\n", want: "base DSH patch"},
		{name: "malformed source", source: "- id: [\n", want: "provider DSH patch"},
		{name: "base mapping", base: "id: acp\n", want: "top-level array"},
		{name: "source scalar", source: "fixture\n", want: "top-level array"},
		{name: "multiple documents", source: "[]\n---\n[]\n", want: "exactly one YAML document"},
		{name: "base duplicate provider", base: "- id: llm-pi-ai\n  config:\n    providers:\n      repeated: {}\n      repeated: {}\n", source: "- id: llm-pi-ai\n  config: {providers: {new: {}}}\n", want: "duplicate mapping key"},
		{name: "source duplicate provider", source: "- id: llm-pi-ai\n  config:\n    providers:\n      repeated: {}\n      repeated: {}\n", want: "duplicate mapping key"},
		{name: "source duplicate across entries", source: "- id: llm-pi-ai\n  config:\n    providers:\n      repeated: {}\n      repeated: {}\n- name: '@deepseek-ai/dsh-llm-pi-ai'\n  config: {providers: {repeated: {}}}\n", want: "duplicate mapping key"},
		{name: "source providers is sequence", source: "- id: llm-pi-ai\n  config: {providers: [FIXTURE_SECRET_VALUE]}\n", want: "providers must be a mapping"},
		{name: "base config invalid", base: "- id: llm-pi-ai\n  config: [FIXTURE_SECRET_VALUE]\n", source: "- id: llm-pi-ai\n  config: {providers: {new: {}}}\n", want: "config must be a mapping"},
		{name: "base providers invalid", base: "- id: llm-pi-ai\n  config: {providers: [FIXTURE_SECRET_VALUE]}\n", source: "- id: llm-pi-ai\n  config: {providers: {new: {}}}\n", want: "providers must be a mapping"},
		{name: "duplicate mapping key", base: "- id: llm-pi-ai\n  id: other\n  config: {providers: {new: {}}}\n", want: "base DSH patch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := tc.base
			if base == "" {
				base = "[]\n"
			}
			_, err := MergeDSHProviderPatch([]byte(base), []byte(tc.source))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			for _, forbidden := range []string{"FIXTURE_SECRET_VALUE", "sk-fixture-not-a-real-key", "repeated", "other", "baseURL"} {
				if strings.Contains(err.Error(), forbidden) {
					t.Fatalf("error echoed fixture value %q: %v", forbidden, err)
				}
			}
		})
	}
}

func TestMergeDSHProviderPatchErrorRedactsYAMLSourceValues(t *testing.T) {
	secret := "FIXTURE_SECRET_VALUE"
	_, err := MergeDSHProviderPatch([]byte(dshProviderBaseFixture), []byte("- id: '"+secret+"'\n  config: [\n"))
	if err == nil {
		t.Fatal("expected malformed YAML error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("malformed YAML error echoed a source value: %v", err)
	}
}

func TestDSHProviderModelsReadsAllPiAIEntriesInOrder(t *testing.T) {
	patch := []byte(`- name: '@deepseek-ai/dsh-llm-pi-ai'
  config:
    providers:
      stepfun:
        models:
          - id: step-one
            contextWindow: 64000
            maxTokens: 8192
            reasoningEfforts:
              off:
              high: high
          - id: step-two
            contextWindow: 128000
            maxTokens: 16384
            reasoningEfforts:
              low: low
              max: ultra
      no-models:
        apiKeyEnv: FIXTURE_NO_MODELS_KEY
      qiniuyun:
        models:
          - id: qiniu-one
            contextWindow: 32000
            maxTokens: 4096
- id: agent-default-model
  config:
    model: ignored
- id: llm-pi-ai
  config:
    providers:
      localmodels:
        models:
          - id: local-one
            maxTokens: 2048
`)
	got, err := DSHProviderModels(patch)
	if err != nil {
		t.Fatal(err)
	}
	want := []DSHProviderModel{
		{Provider: "stepfun", Model: "step-one", ContextWindow: 64000, MaxTokens: 8192, ReasoningEfforts: []string{"off", "high"}},
		{Provider: "stepfun", Model: "step-two", ContextWindow: 128000, MaxTokens: 16384, ReasoningEfforts: []string{"low", "max"}},
		{Provider: "qiniuyun", Model: "qiniu-one", ContextWindow: 32000, MaxTokens: 4096},
		{Provider: "localmodels", Model: "local-one", MaxTokens: 2048},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
}

func TestDSHApplyProviderMetadataSetsPerModelEfforts(t *testing.T) {
	patch := filepath.Join(t.TempDir(), "providers.yml")
	writeDSHFixture(t, patch, `- id: llm-pi-ai
  config:
    providers:
      stepfun:
        models:
          - id: step-5
            contextWindow: 256000
            reasoningEfforts:
              off:
              high: high
      qiniuyun:
        models:
          - id: qiniu-chat
`)
	models := ModelList{Models: []ModelOption{
		{ID: `["stepfun","step-5"]`},
		{ID: `["qiniuyun","qiniu-chat"]`, Effort: &EffortSupport{Options: []EffortOption{{Value: "low"}}}},
		{ID: `["localmodels","localmodels-agent"]`, Effort: &EffortSupport{Options: []EffortOption{{Value: "low"}}}},
	}}
	if err := dshApplyProviderMetadata(&models, map[string]string{"DSH_PATCH_PATH": patch}); err != nil {
		t.Fatal(err)
	}
	if models.Models[0].ContextWindow != 256000 || models.Models[0].Effort == nil || len(models.Models[0].Effort.Options) != 2 {
		t.Fatalf("Stepfun metadata = %+v", models.Models[0])
	}
	if models.Models[1].Effort != nil {
		t.Fatalf("unconfigured provider inherited efforts: %+v", models.Models[1])
	}
	if models.Models[2].Effort == nil || models.Models[2].Effort.Options[0].Value != "low" {
		t.Fatalf("ACP fallback effort was lost: %+v", models.Models[2])
	}
}

func TestDSHProviderModelsNoListsReturnsEmpty(t *testing.T) {
	got, err := DSHProviderModels([]byte("- id: llm-pi-ai\n  config: {providers: {stepfun: {}, qiniuyun: {apiKeyEnv: FIXTURE_KEY}}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("models = %#v, want empty", got)
	}
}

func TestDSHProviderModelsRejectsInvalidMetadata(t *testing.T) {
	cases := []string{
		"- id: llm-pi-ai\n  config: {providers: {stepfun: {models: [{name: missing-id}]}}}\n",
		"- id: llm-pi-ai\n  config: {providers: {stepfun: {models: [{id: model, contextWindow: nope}]}}}\n",
		"- id: llm-pi-ai\n  config: {providers: {stepfun: {models: [{id: model, maxTokens: -1}]}}}\n",
		"- id: llm-pi-ai\n  config: {providers: {stepfun: {models: [{id: model, reasoningEfforts: []}]}}}\n",
	}
	for _, patch := range cases {
		if _, err := DSHProviderModels([]byte(patch)); err == nil {
			t.Fatalf("expected error for %s", patch)
		}
	}
}

func TestDSHProviderParsersRejectDuplicateProviders(t *testing.T) {
	patch := []byte("- id: llm-pi-ai\n  config:\n    providers:\n      repeated: {}\n      repeated: {}\n")
	if _, err := DSHProviderModels(patch); err == nil {
		t.Fatal("DSHProviderModels accepted duplicate providers")
	}
	if _, err := DSHProviderCredentialRefs(patch); err == nil {
		t.Fatal("DSHProviderCredentialRefs accepted duplicate providers")
	}
}

func TestDSHProviderCredentialRefsDeduplicatesInOrder(t *testing.T) {
	patch := []byte(`- name: '@deepseek-ai/dsh-llm-pi-ai'
  config:
    providers:
      stepfun:
        apiKeyEnv: FIXTURE_STEPFUN_KEY
      qiniuyun:
        apiKeyEnv: FIXTURE_QINIUYUN_KEY
      localmodels:
        apiKeyEnv: FIXTURE_STEPFUN_KEY
      empty:
        apiKeyEnv: ''
      absent: {}
- id: llm-pi-ai
  config:
    providers:
      another:
        apiKeyEnv: _FIXTURE_KEY_2
      repeat:
        apiKeyEnv: FIXTURE_QINIUYUN_KEY
- id: acp
  config:
    apiKeyEnv: FIXTURE_IGNORED_KEY
`)
	got, err := DSHProviderCredentialRefs(patch)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"FIXTURE_STEPFUN_KEY", "FIXTURE_QINIUYUN_KEY", "_FIXTURE_KEY_2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("credential refs = %v, want %v", got, want)
	}
}

func TestDSHProviderCredentialRefsRejectsInvalidReferences(t *testing.T) {
	for _, ref := range []string{"1FIXTURE_KEY", "FIXTURE-KEY", "FIXTURE KEY", "FIXTURE.KEY", "FIXTURE/KEY", "FIXTURE_KEY=value"} {
		patch := []byte("- id: llm-pi-ai\n  config: {providers: {stepfun: {apiKeyEnv: '" + ref + "'}}}\n")
		if _, err := DSHProviderCredentialRefs(patch); err == nil {
			t.Fatalf("expected error for invalid reference %q", ref)
		}
	}
	for _, value := range []string{"123", "true", "!FIXTURE_TAG FIXTURE_KEY"} {
		patch := []byte("- id: llm-pi-ai\n  config: {providers: {stepfun: {apiKeyEnv: " + value + "}}}\n")
		if _, err := DSHProviderCredentialRefs(patch); err == nil {
			t.Fatalf("expected error for non-string reference %s", value)
		}
	}
}

func decodeDSHPatchForTest(t *testing.T, patch []byte) []*yaml.Node {
	t.Helper()
	entries, err := decodeDSHPatch(patch)
	if err != nil {
		t.Fatalf("decode output: %v\n%s", err, patch)
	}
	return entries
}

func dshTestMappingValue(mapping *yaml.Node, key string) *yaml.Node {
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

func dshTestPath(node *yaml.Node, keys ...string) string {
	value := dshTestPathNode(node, keys...)
	if value == nil || value.Kind != yaml.ScalarNode {
		return ""
	}
	return value.Value
}

func dshTestPathNode(node *yaml.Node, keys ...string) *yaml.Node {
	for _, key := range keys {
		if node != nil && node.Kind == yaml.ScalarNode {
			return nil
		}
		node = dshTestMappingValue(node, key)
	}
	return node
}

func dshTestProviderNode(providers *yaml.Node, name string) *yaml.Node {
	return dshTestMappingValue(providers, name)
}

func dshTestMappingKeys(mapping *yaml.Node) []string {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	keys := make([]string, 0, len(mapping.Content)/2)
	for i := 0; i < len(mapping.Content); i += 2 {
		keys = append(keys, mapping.Content[i].Value)
	}
	return keys
}
