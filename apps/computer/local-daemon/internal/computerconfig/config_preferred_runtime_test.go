package computerconfig

import "testing"

func TestPreferredRuntimeConfigKeepsAnEnabledRuntime(t *testing.T) {
	for _, test := range []struct {
		field string
		want  string
	}{
		{field: `,"preferred_runtime":"pi"`, want: "pi"},
		{field: `,"enabled_runtimes":["pi","claude"],"preferred_runtime":"pi"`, want: "pi"},
		{field: `,"preferred_runtime":"dsh"`, want: "dsh"},
		{field: `,"enabled_runtimes":["dsh","codex"],"preferred_runtime":"dsh"`, want: "dsh"},
		{field: `,"preferred_runtime":"zcode"`, want: "zcode"},
		{field: `,"enabled_runtimes":["zcode","codex"],"preferred_runtime":"zcode"`, want: "zcode"},
		{field: `,"preferred_runtime":"stepcode"`, want: "stepcode"},
		{field: `,"enabled_runtimes":["stepcode","dsh"],"preferred_runtime":"stepcode"`, want: "stepcode"},
	} {
		t.Run(test.field, func(t *testing.T) {
			config, err := loadConfigFields(t, test.field)
			if err != nil || config.PreferredRuntime != test.want {
				t.Fatalf("preferred=%q err=%v, want %s", config.PreferredRuntime, err, test.want)
			}
		})
	}
}

func TestPreferredRuntimeConfigOmissionPrefersNone(t *testing.T) {
	config, err := loadConfigFields(t, "")
	if err != nil || config.PreferredRuntime != "" {
		t.Fatalf("preferred=%q err=%v, want none", config.PreferredRuntime, err)
	}
}

func TestPreferredRuntimeConfigRejectsUnsupportedOrDisabledRuntime(t *testing.T) {
	for _, field := range []string{`,"preferred_runtime":"other"`, `,"enabled_runtimes":["codex"],"preferred_runtime":"pi"`} {
		t.Run(field, func(t *testing.T) {
			if _, err := loadConfigFields(t, field); err == nil {
				t.Fatal("invalid preferred Runtime accepted")
			}
		})
	}
}
