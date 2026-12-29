package plugins

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestImportedSkillSurvivesDiscoveryAndOwnerChanges(t *testing.T) {
	opts := Options{PluginsDirectory: t.TempDir(), StateDirectory: t.TempDir()}
	content := []byte("---\nname: sample\ndescription: >-\n  Two lines\n  of text.\n---\nDo something.")
	icon := `<svg><path fill="url(#gradient)"/></svg>`
	metadata, err := json.Marshal(map[string]any{
		"icon":   []byte(icon),
		"skills": []any{map[string]any{"markdown": content, "sizes": []int{len(content)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := ImportManifest(bytes.NewReader(metadata))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(opts.PluginsDirectory, "sample")
	skill := filepath.Join(dir, "skills", "sample", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(opts)
	defer m.Close()
	installed := m.MonitorSnapshot(t.Context())
	if len(installed.Plugins) != 1 || installed.Plugins[0].Description != "Two lines of text." || installed.Plugins[0].IconSvg != icon {
		t.Fatalf("import and discovery disagree: %+v", installed.Plugins)
	}
	for _, enabled := range []bool{true, false, true} {
		if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "sample", Fingerprint: installed.Plugins[0].Fingerprint, Enabled: &enabled}); err != nil {
			t.Fatal(err)
		}
		if got := m.MonitorSnapshot(t.Context()).Plugins[0].Enabled; got != enabled {
			t.Fatalf("published enabled = %v, want %v", got, enabled)
		}
	}

	restarted := NewManager(opts)
	defer restarted.Close()
	if !restarted.MonitorSnapshot(t.Context()).Plugins[0].Enabled {
		t.Fatal("reviewed Skill was not restored")
	}
	if err := os.WriteFile(skill, append(content, '!'), 0o600); err != nil {
		t.Fatal(err)
	}
	if !restarted.MonitorSnapshot(t.Context()).Plugins[0].Enabled {
		t.Fatal("monitor unexpectedly rescanned the bundle between sweeps")
	}
	restarted.lastScan = time.Now().Add(-time.Minute)
	if restarted.MonitorSnapshot(t.Context()).Plugins[0].Enabled {
		t.Fatal("periodic integrity check did not suspend a changed Skill")
	}
}

func TestSkillAuthorizationOrigins(t *testing.T) {
	spec := Spec{ID: "calendar", Name: "Calendar", Skills: []SkillSpec{{Name: "calendar", Description: "Calendar access"}}}
	spec.Authorization = &CLIAuthorization{Origins: []string{"https://LOGIN.example.org/"}}
	normalized, err := normalizeLocalSpec(spec, nil)
	if err != nil || normalized.Authorization.Origins[0] != "https://login.example.org" {
		t.Fatalf("invalid origin normalization: %v", err)
	}
	for _, raw := range []string{"http://login.example.org", "https://login.example.org/other", "https://*.example.org", "https://localhost", "https://127.0.0.1", "https://a.local", "https://login.example.org:8080", "https://a@example.org", "https://login.example.org/"} {
		spec.Authorization = &CLIAuthorization{Origins: []string{"https://login.example.org", raw}}
		if _, err := normalizeLocalSpec(spec, nil); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	spec.Skills = nil
	spec.Command = "test"
	spec.Authorization = &CLIAuthorization{Origins: []string{"https://login.example.org"}}
	if _, err := normalizeLocalSpec(spec, nil); err == nil {
		t.Error("accepted origins without a Skill")
	}
}

func TestMonitorRechecksAllDependencyContentOnLaunch(t *testing.T) {
	opts := Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()}
	write := func(name, value string) {
		t.Helper()
		file := filepath.Join(opts.PluginsDirectory, "notes", name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("manifest.json", `{"id":"notes","name":"Notes","authorization":{"origins":["https://login.example.org"]},"allowed_env":[{"key":"TOKEN","label":"Key","secret":true}]}`)
	write("skills/notes/SKILL.md", "---\nname: notes\ndescription: Test notes\n---\nTest.")
	write(dependencies+"/.bin/notes", "launcher")
	module := dependencies + "/demo/dist/"
	write(module+"entry.js", "original")
	m := NewManager(opts)
	defer m.Close()
	fp := consent(t, m, "notes")
	state := storedState{Plugins: map[string]storedPluginEntry{"notes": {Fingerprint: fp, Enabled: boolPtrForTest(true), Env: map[string]string{"TOKEN": "test"}, OAuth: map[string]oauthGrant{"demo": {ID: "original"}}}}}
	if err := m.writeStore(state); err != nil {
		t.Fatal(err)
	}
	check := func(m *Manager, enabled bool) {
		t.Helper()
		m.lastScan = time.Time{}
		got := m.MonitorSnapshot(t.Context()).Plugins[0]
		if got.Enabled != enabled || (got.Fingerprint == fp) != enabled || (len(got.AuthorizationOrigins) == 1) != enabled {
			t.Fatalf("mismatched grant: %+v", got)
		}
	}
	check(m, true)
	before := m.active["notes"].spec.verifiedAt
	write(module+"entry.js", "original")
	check(m, true)
	if m.active["notes"].spec.verifiedAt != before {
		t.Fatal("warm probe repeated full dependency verification")
	}
	if diag, err := m.Configure(t.Context(), ConfigureInput{PluginID: "notes", Fingerprint: fp, Enabled: boolPtrForTest(true)}); err != nil || len(diag.AuthorizationOrigins) != 1 || len(diag.Skills) != 1 {
		t.Fatalf("owner response lost mounted Skill authorization: %v", err)
	}
	cold := NewManager(opts)
	defer cold.Close()
	check(cold, true)
	restored, err := cold.readStore()
	if err != nil || restored.Plugins["notes"].Env["TOKEN"] != "test" || restored.Plugins["notes"].OAuth["demo"].ID != "original" {
		t.Fatal("cache write lost credentials")
	}
	write(dependencies+"/.bin/notes", "changed")
	check(m, false)
	write(dependencies+"/.bin/notes", "launcher")
	check(m, true)
	write(dependencies+"/.cache/indirect.js", "changed")
	if cold.active["notes"].spec.matchesFingerprint() {
		t.Fatal("dependency cache content escaped review")
	}
	if err := os.RemoveAll(filepath.Join(opts.PluginsDirectory, "notes", dependencies, ".cache")); err != nil {
		t.Fatal(err)
	}
	write(module+"entry.js", "changed")
	if m.Discover(t.Context(), nil).Plugins[0].Enabled {
		t.Fatal("explicit discovery missed dependency change")
	}
	item := cold.active["notes"]
	item.spec.verifiedAt = time.Now().Add(-dependencyCheckInterval)
	cold.active["notes"] = item
	check(cold, false)
}

// Installed programs hold tens of thousands of files, which Windows can take
// minutes to read. Different bytes under the same size and time show whether a
// check read them again.
func TestUnchangedDependenciesAreReadOnce(t *testing.T) {
	opts := Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()}
	root := filepath.Join(opts.PluginsDirectory, "notes")
	entry := filepath.Join(root, dependencies, "demo", "entry.js")
	settled := time.Now().Add(-time.Hour)
	write := func(contents string, modified time.Time) {
		t.Helper()
		writePublicationFile(t, entry, contents)
		if err := os.Chtimes(entry, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"notes","name":"Notes","allowed_env":[{"key":"TOKEN","label":"Key","secret":true}]}`)
	writePublicationFile(t, filepath.Join(root, "skills", "notes", "SKILL.md"), "---\nname: notes\ndescription: Test notes\n---\nTest.")
	m := NewManager(opts)
	defer m.Close()
	m.Discover(t.Context(), nil)
	reviewed, err := hashTree(root, installationContents)
	if err != nil {
		t.Fatal(err)
	}
	write("first", settled)
	fp, err := hashTree(root, packageContents)
	if err != nil {
		t.Fatal(err)
	}
	// A failed install is rolled back, so it must leave no check behind.
	notes := m.active["notes"].spec
	unsaved := storedState{Plugins: map[string]storedPluginEntry{"notes": {Fingerprint: notes.fingerprint, Env: map[string]string{"TOKEN": strings.Repeat("x", maxStoreBytes)}}}}
	if err := m.acceptRuntime(unsaved, notes, reviewed); err == nil || len(m.readChecks()) != 0 {
		t.Fatalf("kept the check of a failed install: %v", err)
	}
	if err := m.acceptRuntime(storedState{}, notes, reviewed); err != nil {
		t.Fatal(err)
	}

	write("other", settled)
	if got := m.Discover(t.Context(), nil).Plugins[0].Fingerprint; got != fp {
		t.Fatal("discovery after an install read every dependency again")
	}
	save := ConfigureInput{PluginID: "notes", Fingerprint: fp, Enabled: new(true), EnvEntries: []wire.PluginEnvEntry{{Key: "TOKEN", Value: "test"}}}
	if diag, err := m.Configure(t.Context(), save); err != nil || !diag.Enabled {
		t.Fatalf("saving a key read every dependency again: %v", err)
	}
	if !m.active["notes"].spec.matchesFingerprint() {
		t.Fatal("starting a process read every dependency again")
	}
	restarted := NewManager(opts)
	defer restarted.Close()
	restarted.StartupSnapshot(t.Context())
	if spec := restarted.active["notes"].spec; spec.fingerprint != fp || !spec.matchesFingerprint() {
		t.Fatal("a restart read every dependency again")
	}

	// A save can read the package and then fail. A monitor sweep that overlaps or
	// follows it must keep that result, or a retry would read everything again.
	seen := m.readChecks()
	overlapping, err := scanLocalManifests(t.Context(), m.pluginsDir, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	touched := settled.Add(time.Minute)
	write("first", touched)
	if _, err := m.lookupSpecForConfigure("notes"); err != nil {
		t.Fatal(err)
	}
	m.recordChecks(seen, overlapping...)
	m.lastScan = time.Time{}
	m.MonitorSnapshot(t.Context())
	write("other", touched)
	if !m.active["notes"].spec.matchesFingerprint() || m.readChecks()["notes"].Stamp != m.active["notes"].spec.stamp {
		t.Fatal("a monitor sweep discarded a newer check")
	}

	write("other", settled)
	if _, err := m.lookupSpecForConfigure("notes"); err != nil {
		t.Fatal(err)
	}
	changed := m.readChecks()["notes"]
	m.lastScan = time.Time{}
	m.MonitorSnapshot(t.Context())
	if changed.Fingerprint == fp || m.readChecks()["notes"] != changed {
		t.Fatal("a monitor sweep saved the result it reused")
	}
	if m.active["notes"].spec.matchesFingerprint() || m.Discover(t.Context(), nil).Plugins[0].Enabled {
		t.Fatal("missed a changed dependency of the same size")
	}
	// A lost or damaged record costs one full read and never the grant.
	write("first", settled)
	m.Discover(t.Context(), nil)
	for _, record := range []string{"damaged", fmt.Sprintf(`{"notes":{"stamp":%q}}`, m.readChecks()["notes"].Stamp)} {
		writePublicationFile(t, filepath.Join(opts.StateDirectory, checksFileName), record)
		if got := m.Discover(t.Context(), nil).Plugins[0]; got.Fingerprint != fp || !got.Enabled {
			t.Fatalf("lost the grant of an unchanged package: %+v", got)
		}
	}
}

func TestRejectLinkedSkillsRoot(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(external, "notes"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(external, "notes", "SKILL.md"), []byte("---\nname: notes\ndescription: Test notes\n---\nTest."), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(root, "skills")); err != nil {
		t.Skip(err)
	}
	if len(discoverPluginSkills(root)) != 0 {
		t.Fatal("followed an external skills directory")
	}
}

func TestManifestVersionAndNPMValidationAgreeAcrossImportAndDiscovery(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		field string
		valid bool
	}{
		{"", true},
		{`,"manifest_version":1`, true},
		{`,"manifest_version":2`, false},
		{`,"manifest_version":0`, false},
		{`,"manifest_version":-1`, false},
		{`,"manifest_version":1.5`, false},
		{`,"manifest_version":null`, false},
		{`,"manifest_version":"1"`, false},
		{`,"npm_package":"@sample/tool@1.0.0-rc.2"`, true},
		{`,"npm_package":"tool"`, false},
		{`,"npm_package":"tool@latest"`, false},
		{`,"npm_package":"tool@01.0.0"`, false},
		{`,"connectors":[{"id":"tools","name":"Tools","transport":"stdio","command":"demo","npm_package":"tool@^1"}]`, false},
		{`,"platforms":["linux","linux"]`, false},
		{`,"platforms":["unknown"]`, false},
		{`,"requirements":["../tool"]`, false},
		{`,"requirements":["tool","tool"]`, false},
	} {
		raw := []byte(fmt.Sprintf(`{"id":"demo","name":"Demo","command":"demo"%s}`, tc.field))
		input, err := json.Marshal(map[string][]byte{"manifest": raw})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ImportManifest(bytes.NewReader(input))
		if (err == nil) != tc.valid || tc.valid && !bytes.Contains(got, []byte(`"manifest_version": 1`)) {
			t.Errorf("import %s: %s %v", tc.field, got, err)
		}
		if err := os.WriteFile(filepath.Join(root, "demo.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if found := LoadLocalManifests(root); (len(found) == 1) != tc.valid {
			t.Errorf("discovery %s: %+v", tc.field, found)
		}
	}
}

func TestUnsupportedPlatformCannotActivateAnInstalledGrant(t *testing.T) {
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	manifest := fmt.Sprintf(`{"id":"demo","name":"Demo","platforms":[%q]}`, other)
	m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()})
	defer m.Close()
	root := filepath.Join(m.pluginsDir, "demo")
	writePublicationFile(t, filepath.Join(root, "manifest.json"), manifest)
	writePublicationFile(t, filepath.Join(root, "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: Demo\n---\nTest")
	if _, err := PackageMetadata(m.pluginsDir); err != nil {
		t.Fatalf("offline inspection is platform independent: %v", err)
	}
	fp := consent(t, m, "demo")
	if err := m.writeStore(storedState{AllowUnverified: true, Plugins: map[string]storedPluginEntry{
		"demo": {Fingerprint: fp, Enabled: new(true)},
	}}); err != nil {
		t.Fatal(err)
	}
	diag := m.Discover(t.Context(), nil).Plugins[0]
	if diag.Enabled || diag.Status != "error" || diag.Error == nil || len(diag.Skills) != 0 || m.ActiveSkills().Root != "" {
		t.Fatalf("incompatible package activated: %+v", diag)
	}
	if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "demo", Fingerprint: fp, Enabled: new(true)}); err == nil {
		t.Fatal("enabled incompatible plugin")
	}
	if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "demo", Fingerprint: fp, Uninstall: true}); err != nil {
		t.Fatal(err)
	}
}

func TestPackageExecutableNeedsExecuteBitsOnlyWhereTheHostHasThem(t *testing.T) {
	spec := Spec{ID: "sample", sourcePath: filepath.Join(t.TempDir(), "sample")}
	writePublicationFile(t, filepath.Join(spec.sourcePath, "bin", "tool"), "test")
	_, path, _ := spec.packageExecutable("tool", false, "bin")
	if found := path != ""; found != (runtime.GOOS == "windows") {
		t.Fatalf("bundled command without execute bits found = %v on %s", found, runtime.GOOS)
	}
}

func TestPackageMetadataUsesOnlyDiscoveredCapabilitiesAndBundledFiles(t *testing.T) {
	root := t.TempDir()
	write := func(name, data string, perm os.FileMode) {
		t.Helper()
		path := filepath.Join(root, "sample", name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), perm); err != nil {
			t.Fatal(err)
		}
	}
	write("manifest.yaml", `id: sample
name: Sample
runtime:
  install_hint: Run the tool.
platforms: [macos, linux]
connectors:
  - {id: search, name: Search, transport: http, url: "https://example.org/mcp"}
`, 0600)
	write("skills/docs/SKILL.md", "---\nname: docs\ndescription: Help\n---\nContent", 0600)
	check := func(want ...string) {
		t.Helper()
		got, err := PackageMetadata(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range want {
			if !strings.Contains(string(got), field) {
				t.Errorf("missing %s in %s", field, got)
			}
		}
		if strings.Contains(string(got), "sensitive") {
			t.Fatal("arguments escaped into the public metadata")
		}
	}
	check(`"runs_local_code":false`, `"capabilities":["connector","skill"]`, `"platforms":["macos","linux"]`, `"connector_urls":["https://example.org/mcp"]`)
	write("skills/docs/scripts/tool.sh", "exit 1", 0600)
	check(`"runs_local_code":true`)
	write("manifest.yaml", `id: sample
name: Sample
command: sample
args: [sensitive]
requirements: [node]
connectors:
  - {id: local, name: Local, transport: stdio, command: search, npm_package: "tool@1.2.3"}
`, 0600)
	check(`"requirements":["node","sample"]`, `"npm_packages":["tool@1.2.3"]`, `"connector_urls":[]`)
	write("runtime/node_modules/.bin/search", "exit 1", 0700)
	check(`"npm_packages":["tool@1.2.3"]`)
	write("bin/sample", "exit 1", 0700)
	check(`"requirements":["node"]`)
	write("bin/tool.exe", "test", 0700)
	for _, platform := range []string{"windows", "linux"} {
		write("manifest.yaml", "id: sample\nname: Sample\ncommand: tool\nplatforms: ["+platform+"]\n", 0600)
		if platform == "windows" {
			check(`"requirements":[]`)
		} else {
			check(`"requirements":["tool"]`)
		}
	}
	for _, field := range []string{"command: /opt/local/tool", `connectors: [{id: local, name: Local, transport: stdio, command: /opt/local/tool}]`} {
		write("manifest.yaml", "id: sample\nname: Sample\n"+field+"\n", 0600)
		if data, err := PackageMetadata(root); err == nil || len(data) != 0 {
			t.Fatal("published a local executable path")
		}
	}
	write("manifest.yaml", "id: sample\nname: Sample\nmanifest_version: 2\ncommand: sample\n", 0600)
	if _, err := PackageMetadata(root); err == nil {
		t.Fatal("accepted an unsupported package")
	}
	if specs := LoadLocalManifests(root); len(specs) != 1 || !specs[0].unverified || specs[0].Command != "" {
		t.Fatal("unsupported package must remain removable but inert")
	}
}

// writeReceipt records the current contents as Desktop does after a
// marketplace install.
func writeReceipt(t *testing.T, root, repo string) {
	t.Helper()
	digest, err := hashTree(root, installationContents)
	if err != nil {
		t.Fatal(err)
	}
	writePublicationFile(t, filepath.Join(root, receiptFile), fmt.Sprintf(`{"id":"demo","version":"1.0.0","repo":%q,"contentDigest":%q}`, repo, digest))
}

func TestOnlyUnmodifiedOfficialPackagesRunWithoutTheSwitch(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, root string)
		runs    bool
	}{
		"official":           {func(t *testing.T, root string) { writeReceipt(t, root, officialMarketplace) }, true},
		"no receipt":         {func(*testing.T, string) {}, false},
		"other marketplace":  {func(t *testing.T, root string) { writeReceipt(t, root, "example/linger-plugins") }, false},
		"unreadable receipt": {func(t *testing.T, root string) { writePublicationFile(t, filepath.Join(root, receiptFile), "{") }, false},
		"edited contents": {func(t *testing.T, root string) {
			writeReceipt(t, root, officialMarketplace)
			writePublicationFile(t, filepath.Join(root, "bin", "chat"), "edited")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()})
			defer m.Close()
			root := filepath.Join(m.pluginsDir, "demo")
			writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"demo","name":"Demo","channels":[{"id":"chat","name":"Chat","command":"chat","transport":"stdio"}]}`)
			writePublicationFile(t, filepath.Join(root, "skills", "notes", "SKILL.md"), "---\nname: notes\ndescription: Notes\n---\nTest")
			writePublicationFile(t, filepath.Join(root, "skills", "notes", "scripts", "run.sh"), "fixture")
			writePublicationFile(t, filepath.Join(root, "bin", "chat"), "fixture")
			if err := os.Chmod(filepath.Join(root, "bin", "chat"), 0o700); err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, root)
			if diag := m.Discover(t.Context(), nil).Plugins[0]; diag.Enabled {
				t.Fatal("a marketplace install must not enable the plugin")
			}
			check := func(diag wire.PluginDiagnostic, runs bool) {
				t.Helper()
				mounted := m.ActiveSkills().Root != ""
				if (diag.Status == "ready") != runs || (diag.Channels[0].Status == "pairable") != runs || mounted != runs {
					t.Fatalf("runs=%v, mounted=%v: %+v", runs, mounted, diag)
				}
				if (diag.AllowUnverified != nil) != tc.runs {
					t.Fatalf("reported permission %v", diag.AllowUnverified)
				}
			}
			check(enablePackage(t, m, "demo"), tc.runs)
			for _, allow := range []bool{true, false} {
				if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: &allow}); err != nil {
					t.Fatal(err)
				}
				// Turning the switch off takes effect before the next scan.
				if !allow {
					check(m.CurrentSnapshot().Plugins[0], tc.runs)
				}
				check(m.Discover(t.Context(), nil).Plugins[0], allow || tc.runs)
			}
			if m.CurrentSnapshot().AllowUnverified {
				t.Fatal("the plugin changed the reported switch")
			}
		})
	}
}

func TestInstallationDigestUsesLogicalIDAndDoesNotWeakenConsent(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "notes")
	digest := func() string {
		t.Helper()
		got, err := InstallationDigest(dir, "notes")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if digest() != "" {
		t.Fatal("occupied empty destination")
	}
	writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"notes","name":"Notes","command":"sample"}`)
	original := digest()
	writePublicationFile(t, filepath.Join(root, ".linger-source"), original)
	if original == "" || digest() != original {
		t.Fatal("receipt must not invalidate its own content digest")
	}
	if full, err := hashTree(root, packageContents); err != nil || full == original {
		t.Fatalf("the grant must cover the receipt: %v", err)
	}
	before, _ := hashTree(root, packageContents)
	writePublicationFile(t, filepath.Join(root, "runtime", "node_modules", "sample", "index.js"), "sample")
	if digest() != original {
		t.Fatal("installed programs are not part of the published package")
	}
	if after, err := hashTree(root, packageContents); err != nil || after == before {
		t.Fatalf("the grant must cover installed programs: %v", err)
	}
	writePublicationFile(t, filepath.Join(root, "bin", "sample"), "sample")
	if digest() == original {
		t.Fatal("missed a local change")
	}
	writePublicationFile(t, filepath.Join(dir, "zzz.YML"), "id: notes\nname: Other\ncommand: other\n")
	if _, err := InstallationDigest(dir, "notes"); err == nil {
		t.Fatal("ignored a flat manifest sorted after the package")
	}
}
