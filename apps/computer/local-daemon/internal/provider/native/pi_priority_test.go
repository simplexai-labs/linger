package native

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNormalizePiSkydivePriority(t *testing.T) {
	cases := map[string]string{
		"foreground":   "foreground",
		" FOREGROUND ": "foreground",
		"background":   "background",
		"Background":   "background",
		"":             "",
		"high":         "",
		"normal":       "",
	}
	for input, want := range cases {
		if got := NormalizePiSkydivePriority(input); got != want {
			t.Fatalf("NormalizePiSkydivePriority(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPiModelSessionSignatureSeparatesPriorities(t *testing.T) {
	rt := PiModelRuntime{Executable: "/bin/pi", Model: "localmodels-lib-1/qwen", LocalEngine: "polystrata"}
	fg := piModelSessionSignature(rt, PiModelCall{Instructions: "sys", SkydivePriority: "foreground"})
	bg := piModelSessionSignature(rt, PiModelCall{Instructions: "sys", SkydivePriority: "background"})
	if fg == bg {
		t.Fatal("foreground and background PiModelSessions produced identical signature")
	}
}

func TestWritePiProviderExtensionPriorityHeaderScoping(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	scratch := t.TempDir()
	extPath, err := WritePiProviderExtension(scratch, PiProviderExtensionOptions{
		SkydivePriority: "background",
	})
	if err != nil {
		t.Fatalf("WritePiProviderExtension: %v", err)
	}
	script := `
import { pathToFileURL } from "node:url";
async function main() {
  const mod = await import(pathToFileURL(process.argv[2]).href);
  const handlers = {};
  mod.default({
    on(name, fn) {
      handlers[name] = fn;
    },
  });
  if (handlers.before_provider_request) {
    throw new Error("before_provider_request should not be registered without schema");
  }
  if (!handlers.before_provider_headers) {
    throw new Error("before_provider_headers was not registered");
  }
  const results = {};
  for (const [label, baseUrl, initHeaders] of [
    ["loopback", "http://127.0.0.1:18426/v1", {}],
    ["lan_rfc1918", "http://192.168.10.118:18426/v1", {}],
    ["mdns_local", "http://mac-studio.local:8080/v1", {}],
    ["ipv6_ula", "http://[fd00::1]:18426/v1", {}],
    ["ipv6_link_local", "http://[febf::1]:18426/v1", {}],
    ["ipv4_mapped_loopback", "http://[::ffff:127.0.0.1]:18426/v1", {}],
    ["public_openai", "https://api.openai.com/v1", { "x-skydive-priority": "background" }],
    ["public_anthropic", "https://api.anthropic.com/v1", { "X-Skydive-Priority": "foreground" }],
    ["public_fc_domain", "https://fc.example.com/v1", { "X-Skydive-Priority": "background" }],
    ["public_fd_domain", "https://fd.io/v1", { "x-skydive-priority": "background" }],
    ["non_ula_ipv6_fc", "http://[fc::1]:18426/v1", { "X-Skydive-Priority": "background" }],
    ["bare_dot_local", "http://.local/v1", { "X-Skydive-Priority": "background" }],
  ]) {
    const headers = { ...initHeaders };
    handlers.before_provider_headers({ headers }, { model: { baseUrl } });
    results[label] = headers;
  }
  process.stdout.write(JSON.stringify(results));
}
main().catch((err) => {
  console.error(err);
  process.exit(1);
});
`
	runner := filepath.Join(scratch, "verify.mjs")
	if err := os.WriteFile(runner, []byte(script), 0o600); err != nil {
		t.Fatalf("write verify.mjs: %v", err)
	}
	out, err := exec.CommandContext(t.Context(), nodeBin, runner, extPath).CombinedOutput()
	if err != nil {
		t.Fatalf("node verify failed: %v\n%s", err, string(out))
	}
	var got map[string]map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal output: %v (%s)", err, string(out))
	}
	for _, allowed := range []string{"loopback", "lan_rfc1918", "mdns_local", "ipv6_ula", "ipv6_link_local", "ipv4_mapped_loopback"} {
		if got[allowed]["X-Skydive-Priority"] != "background" {
			t.Fatalf("%s headers = %+v, want X-Skydive-Priority=background", allowed, got[allowed])
		}
	}
	for _, blocked := range []string{"public_openai", "public_anthropic", "public_fc_domain", "public_fd_domain", "non_ula_ipv6_fc", "bare_dot_local"} {
		if v, exists := got[blocked]["X-Skydive-Priority"]; exists && v != nil {
			t.Fatalf("%s leaked X-Skydive-Priority: %+v", blocked, got[blocked])
		}
		if v, exists := got[blocked]["x-skydive-priority"]; exists && v != nil {
			t.Fatalf("%s did not strip lowercase x-skydive-priority: %+v", blocked, got[blocked])
		}
	}
}
