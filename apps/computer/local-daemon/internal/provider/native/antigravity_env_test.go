package native

import (
	"maps"
	"slices"
	"testing"
)

func TestAntigravityEnvironment(t *testing.T) {
	want := map[string]string{
		"GEMINI_API_KEY": "one", "GOOGLE_API_KEY": "two", "AGY_CLI_GRAPHICS": "1",
		"HOME": "home", "USERPROFILE": "profile", "GOOGLE_APPLICATION_CREDENTIALS": "file",
		"GOOGLE_CLOUD_PROJECT": "project", "HTTPS_PROXY": "proxy",
	}
	env := maps.Clone(want)
	for _, key := range []string{"Antigravity_ID", "ANTIGRAVITY_ID", "ClaudeCode", "CLAUDECODE_PARENT", "claude_code_session_id", "Google_Gemini_Base_URL", "GEMINI_BASE_URL", "gemini_api_base_url", "Gemini_Model", "GEMINI_MODEL"} {
		env[key] = "parent"
	}
	before := maps.Clone(env)
	got := AntigravityEnvironment(env)
	if !maps.Equal(got, want) {
		t.Fatalf("filtered environment = %v", got)
	}
	got["HOME"] = "changed"
	if !maps.Equal(env, before) {
		t.Fatal("modified caller environment")
	}
}

func TestAntigravityInvocation(t *testing.T) {
	t.Setenv("GEMINI_MODEL", "host")
	t.Setenv("AGY_CLI_GRAPHICS", "fixture")
	inherited := antigravityInvocation(Invocation{}).Env
	if hasEnvEntry(inherited, "GEMINI_MODEL") || lookupEnvEntryFold(inherited, "AGY_CLI_GRAPHICS") != "fixture" {
		t.Fatal("host environment was not filtered")
	}
	for _, entries := range [][]string{{}, {"ANTIGRAVITY_ID=parent"}} {
		if got := antigravityInvocation(Invocation{Env: entries}).Env; got == nil || len(got) != 0 {
			t.Fatal("explicit environment must stay empty")
		}
	}
	entries := []string{"GEMINI_MODEL=a", "gemini_model=b", "Antigravity_ID=id", "GEMINI_API_KEY=x", "GOOGLE_API_KEY=y", "AGY_CLI_GRAPHICS=1"}
	before := slices.Clone(entries)
	got := antigravityInvocation(Invocation{Env: entries}).Env
	if !slices.Equal(got, before[3:]) {
		t.Fatalf("filtered entries = %v", got)
	}
	got[0] = "changed"
	if !slices.Equal(entries, before) {
		t.Fatal("modified caller entries")
	}
}
