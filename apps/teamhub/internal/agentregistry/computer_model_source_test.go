package agentregistry

import "testing"

func TestModelSourceScopeCoversLegacyByokAgents(t *testing.T) {
	pi := ModelSourceScope{RuntimeType: "pi"}
	byDefault := ModelSourceScope{RuntimeType: "pi", ModelProvider: "localmodels-byok"}
	endpoint := ModelSourceScope{RuntimeType: "pi", ModelProvider: "localmodels-byok-ep-0a1b2c3d"}
	partial := endpoint
	partial.UnaffectedModels = []string{"localmodels-byok-ep-0a1b2c3d/vendor/kept"}
	tests := []struct {
		name         string
		scope        ModelSourceScope
		runtimeType  string
		runtimeModel string
		want         bool
	}{
		{"unscoped matches any runtime", ModelSourceScope{}, "codex", "gpt-5.4", true},
		{"pi scope matches pi agent", pi, "pi", "localmodels-lib-qwen/Qwen", true},
		{"pi scope skips codex subscription", pi, "codex", "gpt-5.4", false},
		{"pi scope skips claude subscription", pi, "claude", "claude-sonnet-4-6", false},
		{"pi scope includes legacy claude BYOK sentinel", pi, "claude", "localmodels-byok", true},
		{"pi scope includes legacy codex BYOK sentinel", pi, "codex", "localmodels-byok", true},
		{"pi scope includes legacy slash BYOK sentinel", pi, "claude", "localmodels/localmodels-byok", true},
		{"endpoint scope matches its own agents", endpoint, "pi", "localmodels-byok-ep-0a1b2c3d/vendor/model", true},
		{"endpoint scope skips the default endpoint", endpoint, "pi", "localmodels-byok/vendor/model", false},
		{"endpoint scope skips another endpoint", endpoint, "pi", "localmodels-byok-ep-ffffffff/vendor/model", false},
		{"endpoint scope skips a legacy sentinel", endpoint, "claude", "localmodels-byok", false},
		{"endpoint scope skips an unaffected model", partial, "pi", "localmodels-byok-ep-0a1b2c3d/vendor/kept", false},
		{"endpoint scope matches a model it no longer enables", partial, "pi", "localmodels-byok-ep-0a1b2c3d/vendor/model", true},
		{"default endpoint scope matches its own agents", byDefault, "pi", "localmodels-byok/vendor/model", true},
		{"default endpoint scope includes a legacy sentinel", byDefault, "claude", "localmodels/localmodels-byok", true},
		{"default endpoint scope skips a local model", byDefault, "pi", "localmodels-lib-qwen/Qwen", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.scope.covers(tc.runtimeType, tc.runtimeModel); got != tc.want {
				t.Fatalf("%+v covers (%q, %q) = %v, want %v", tc.scope, tc.runtimeType, tc.runtimeModel, got, tc.want)
			}
		})
	}
}

func TestMatchesLocalModelTarget(t *testing.T) {
	target := "localmodels-lib-qwen3-4b/Qwen3-4B"
	tests := []struct {
		name          string
		runtimeType   string
		runtimeModel  string
		includeLegacy bool
		want          bool
	}{
		{"direct pi exact match", "pi", target, false, true},
		{"legacy localmodels-library prefix matches direct target", "pi", "localmodels-library/" + target, false, true},
		{"legacy sentinel matches when enabled", "pi", "localmodels/localmodels-agent", true, true},
		{"legacy sentinel skipped when disabled", "pi", "localmodels/localmodels-agent", false, false},
		{"different pi model skipped", "pi", "localmodels-lib-other/Other", true, false},
		{"non-pi runtime skipped", "codex", target, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesLocalModelTarget(tc.runtimeType, tc.runtimeModel, target, tc.includeLegacy); got != tc.want {
				t.Fatalf("matchesLocalModelTarget(%q, %q, %q, %v) = %v, want %v",
					tc.runtimeType, tc.runtimeModel, target, tc.includeLegacy, got, tc.want)
			}
		})
	}
}
