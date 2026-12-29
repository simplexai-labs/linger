package plugins

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func writePublicationFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func enablePackage(t *testing.T, m *Manager, id string) wire.PluginDiagnostic {
	t.Helper()
	diag, err := m.Configure(t.Context(), ConfigureInput{PluginID: id, Fingerprint: consent(t, m, id), Enabled: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	return diag
}

func TestSkillPublicationRequiresCurrentComputerGrant(t *testing.T) {
	for _, change := range []string{"instructions", "script", "second computer"} {
		t.Run(change, func(t *testing.T) {
			home := t.TempDir()
			opts := Options{StateDirectory: filepath.Join(home, "one"), Environment: func() map[string]string { return map[string]string{"HOME": home} }, DisableACP: true}
			m := NewManager(opts)
			defer m.Close()
			const doc = "---\nname: %s\ndescription: Notes\n---\nOriginal"
			for _, id := range []string{"alpha", "beta"} {
				root := filepath.Join(m.pluginsDir, id)
				writePublicationFile(t, filepath.Join(root, "manifest.json"), fmt.Sprintf(`{"id":%q,"name":%q}`, id, id))
				writePublicationFile(t, filepath.Join(root, "skills", id, "SKILL.md"), fmt.Sprintf(doc, id))
			}
			enablePackage(t, m, "alpha")
			dst := filepath.Join(m.ActiveSkills().Root, "alpha", "SKILL.md")
			if _, err := os.Stat(dst); err != nil {
				t.Fatal(err)
			}
			if change == "second computer" {
				opts.StateDirectory = filepath.Join(home, "two")
				other := NewManager(opts)
				defer other.Close()
				other.Discover(t.Context(), map[string]string{})
				if other.ActiveSkills().Root != "" {
					t.Fatal("unapproved Skills exposed")
				}
				if _, err := os.Stat(dst); err != nil {
					t.Fatal("second manager removed first mount", err)
				}
				enablePackage(t, other, "beta")
				if other.ActiveSkills().Root == m.ActiveSkills().Root {
					t.Fatal("shared mounts")
				}
				if _, err := os.Stat(filepath.Join(other.ActiveSkills().Root, "alpha")); !os.IsNotExist(err) {
					t.Fatal("other Computer inherited alpha")
				}
				return
			}
			src := filepath.Join(m.pluginsDir, "alpha", "skills", "alpha")
			if change == "script" {
				writePublicationFile(t, filepath.Join(src, "scripts", "notes.txt"), "new file")
			} else {
				writePublicationFile(t, filepath.Join(src, "SKILL.md"), fmt.Sprintf(doc, "alpha")+" updated")
			}
			enablePackage(t, m, "beta")
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Error("changed Skill still published")
			}
			if strings.Contains(m.ActiveSkills().Prompt, "alpha") || !strings.Contains(m.ActiveSkills().Prompt, "beta") {
				t.Error("stale Skill index")
			}
			for _, plugin := range m.inventory.Plugins {
				if plugin.ID == "alpha" && len(plugin.Skills) != 0 {
					t.Error("stale inventory")
				}
			}
		})
	}
}

func TestMissingCommandDiagnosticSurvivesRestart(t *testing.T) {
	root := t.TempDir()
	opts := Options{StateDirectory: filepath.Join(root, "state"), PluginsDirectory: filepath.Join(root, "plugins"), DisableACP: true}
	m := NewManager(opts)
	writePublicationFile(t, filepath.Join(m.pluginsDir, "alpha", "manifest.json"), fmt.Sprintf(`{"id":"alpha","name":"Test","connectors":[{"id":"notes","name":"Notes","transport":"stdio","command":%q}]}`, strings.Repeat("a", 500)))
	if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(true)}); err != nil {
		t.Fatal(err)
	}
	check := func(r wire.PluginDiagnostic) {
		t.Helper()
		if !r.Enabled || len(r.Connectors) != 1 || r.Connectors[0].Status != "not_installed" {
			t.Fatal("expected missing command")
		}
		if n := len(r.Connectors[0].Message); n == 0 || n > 512 {
			t.Errorf("invalid connector diagnostic length %d", n)
		}
	}
	check(enablePackage(t, m, "alpha"))
	m.Close()
	restarted := NewManager(opts)
	defer restarted.Close()
	check(restarted.Discover(t.Context(), map[string]string{}).Plugins[0])
}

func TestPairingViewWireLimits(t *testing.T) {
	valid := func(part wire.PluginPairingComponent) bool {
		return validChallenge("pair", &wire.PluginChannelChallenge{Type: "view", Components: []wire.PluginPairingComponent{part}})
	}
	if !valid(wire.PluginPairingComponent{Type: "notice", Label: strings.Repeat("a", 256), Translations: []byte(`{"fr":"OK"}`)}) {
		t.Fatal("valid translated notice")
	}
	for _, part := range []wire.PluginPairingComponent{
		{Type: "notice", Label: strings.Repeat("a", 257)},
		{Type: "link", Value: strings.Repeat("a", 3073)},
		{Type: "notice", Tone: "bad"},
		{Type: "unknown"},
		{Type: "notice", Translations: []byte(`{"fr":null}`)},
		{Type: "notice", Translations: []byte(`null`)},
		{Type: "notice", Translations: []byte(fmt.Sprintf(`{"fr":%q}`, strings.Repeat("a", 257)))},
		{Type: "select", Options: []wire.PluginPairingOption{{Label: "missing value"}}},
		{Type: "select", Options: []wire.PluginPairingOption{{Value: "one", Label: "OK", Translations: []byte(fmt.Sprintf(`{"fr":%q}`, strings.Repeat("x", 129)))}}},
		{Type: "select", Options: make([]wire.PluginPairingOption, 33)},
	} {
		if valid(part) {
			t.Errorf("accepted invalid %s", part.Type)
		}
	}
}

func TestPackageCheckStopsWhenCanceled(t *testing.T) {
	root := t.TempDir()
	writePublicationFile(t, filepath.Join(root, filepath.FromSlash(dependencies), "index.js"), "code")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	spec := Spec{sourcePath: root}
	if err := spec.verifyPackage(ctx, Spec{}, packageCheck{}); !errors.Is(err, context.Canceled) || spec.fingerprint != "" {
		t.Fatalf("canceled check returned %v and fingerprint %q", err, spec.fingerprint)
	}
}

// countdownContext is canceled after a number of Err calls, so a test can stop
// a scan at every point where it looks for a cancellation.
type countdownContext struct {
	context.Context
	left int
}

func (c *countdownContext) Err() error {
	if c.left == 0 {
		return context.Canceled
	}
	c.left--
	return nil
}

func TestCanceledScanKeepsOnlyFinishedChecks(t *testing.T) {
	root := t.TempDir()
	opts := Options{StateDirectory: filepath.Join(root, "state"), PluginsDirectory: filepath.Join(root, "plugins"), DisableACP: true}
	for _, id := range []string{"alpha", "beta"} {
		writePublicationFile(t, filepath.Join(opts.PluginsDirectory, id, "manifest.json"), fmt.Sprintf(`{"id":%q,"name":"Test","connectors":[{"id":"notes","name":"Notes","transport":"stdio","command":"missing"}]}`, id))
		writePublicationFile(t, filepath.Join(opts.PluginsDirectory, id, filepath.FromSlash(dependencies), "index.js"), "code")
	}
	if err := NewManager(opts).writeStore(storedState{Plugins: map[string]storedPluginEntry{
		"alpha": {Enabled: new(true), Env: map[string]string{"TOKEN": "test"}},
	}}); err != nil {
		t.Fatal(err)
	}
	lookup := accessVault
	defer func() { accessVault = lookup }()
	accessVault = func(string, string) ([]byte, error) {
		t.Error("a canceled scan opened the vault")
		return nil, context.Canceled
	}
	partial := false
	for calls := 0; ; calls++ {
		ctx := &countdownContext{t.Context(), calls}
		specs, err := scanLocalManifests(ctx, opts.PluginsDirectory, "", nil, nil)
		if err == nil {
			break
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		for _, spec := range specs {
			if spec.unverified {
				t.Fatalf("a cancellation after %d checks rejected %s", calls, spec.ID)
			}
		}
		_ = os.Remove(filepath.Join(opts.StateDirectory, checksFileName))
		m := NewManager(opts)
		// Discovery looks once before it starts the scan.
		snapshot := m.StartupSnapshot(&countdownContext{t.Context(), calls + 1})
		if saved := m.readChecks(); snapshot.PluginInventory != nil || len(saved) != len(specs) {
			t.Fatalf("a cancellation after %d checks saved %d of %d finished checks", calls, len(saved), len(specs))
		}
		m.Close()
		partial = partial || len(specs) == 1
	}
	if !partial {
		t.Fatal("no cancellation fell between the packages")
	}
}

func TestSkillPublicationChecksStagedBytesBeforeAliasing(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "skills", "notes")
	file := filepath.Join(src, "SKILL.md")
	const doc = "---\nname: notes\ndescription: Notes\n---\nOriginal"
	writePublicationFile(t, file, doc)
	spec := Spec{sourcePath: root, Skills: discoverPluginSkills(root)}
	if err := spec.verifyPackage(t.Context(), Spec{}, packageCheck{}); err != nil {
		t.Fatal(err)
	}
	writePublicationFile(t, file, doc+" changed")
	mounts := t.TempDir()
	dest := filepath.Join(mounts, "alias")
	if _, err := publishSkill(mounts, spec.Skills[0], dest); err == nil {
		t.Fatal("published an unreviewed copy")
	}
	if files, err := os.ReadDir(mounts); err != nil || len(files) > 0 {
		t.Fatal("staged files leaked", err)
	}
}

func TestSkillPublicationRepairsChangedMounts(t *testing.T) {
	home := t.TempDir()
	m := NewManager(Options{StateDirectory: filepath.Join(home, "state"), PluginsDirectory: filepath.Join(home, "plugins"), DisableACP: true})
	defer m.Close()
	if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(true)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alpha", "beta"} {
		root := filepath.Join(m.pluginsDir, id)
		writePublicationFile(t, filepath.Join(root, "manifest.json"), fmt.Sprintf(`{"id":%q,"name":%q}`, id, id))
		writePublicationFile(t, filepath.Join(root, "skills", "notes", "SKILL.md"), "---\nname: notes\ndescription: Notes\n---\nOriginal")
		writePublicationFile(t, filepath.Join(root, "skills", "notes", "scripts", "read.sh"), "echo original")
		enablePackage(t, m, id)
		name := "notes"
		if id == "beta" {
			name = "alpha-notes"
		}
		for _, file := range []string{"SKILL.md", "scripts/read.sh"} {
			dst := filepath.Join(m.ActiveSkills().Root, name, file)
			original, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			writePublicationFile(t, dst, "changed")
			snapshot := m.Discover(t.Context(), nil)
			data, err := os.ReadFile(dst)
			if err != nil || string(data) != string(original) || len(snapshot.Plugins[0].Skills) != 1 || !strings.Contains(m.ActiveSkills().Prompt, name) {
				t.Errorf("%s/%s: did not recover reviewed bytes and index: %v", name, file, err)
			}
		}
	}
}

func TestUnverifiedPackageRetainsOnlyADisabledDiagnostic(t *testing.T) {
	m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()})
	defer m.Close()
	root := filepath.Join(m.pluginsDir, "demo")
	writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"demo","name":"Demo","command":"demo"}`)
	old := consent(t, m, "demo")
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "external")); err != nil {
		t.Skip(err)
	}
	snap := m.Discover(t.Context(), nil)
	if len(snap.Plugins) != 1 {
		t.Fatal("package disappeared")
	}
	diag := snap.Plugins[0]
	if diag.Enabled || diag.Error == nil || diag.Status != "error" || old == diag.Fingerprint || len(diag.Capabilities) != 0 {
		t.Fatalf("bad failure projection: %+v", diag)
	}
	for _, fp := range []string{old, diag.Fingerprint} {
		if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "demo", Enabled: new(true), Fingerprint: fp}); err == nil {
			t.Fatal("accepted unverified package")
		}
	}
}

func TestSkillPublicationAllowsStaticAssetsWithoutExecutionConsent(t *testing.T) {
	home := t.TempDir()
	m := NewManager(Options{StateDirectory: filepath.Join(home, "state"), PluginsDirectory: filepath.Join(home, "plugins"), DisableACP: true})
	defer m.Close()
	root := filepath.Join(m.pluginsDir, "demo")
	writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"demo","name":"Demo"}`)
	skill := filepath.Join(root, "skills", "notes")
	writePublicationFile(t, filepath.Join(skill, "SKILL.md"), "---\nname: notes\ndescription: Notes\n---\nTest")
	assets := []string{"LICENSE", "docs/notes.txt", "images/chart.PNG", "templates/example.json", "data/rows.csv", "agents/openai.yaml"}
	for _, asset := range assets {
		writePublicationFile(t, filepath.Join(skill, asset), asset)
	}
	if diag := enablePackage(t, m, "demo"); diag.Status != "ready" {
		t.Fatalf("static Skill unavailable: %s, %+v", diag.Status, diag.Error)
	}
	for _, asset := range assets {
		content, err := os.ReadFile(filepath.Join(m.ActiveSkills().Root, "notes", asset))
		if err != nil || string(content) != asset {
			t.Fatalf("missing mounted asset %s: %v", asset, err)
		}
	}
}

func TestBundledSkillProgramFollowsLocalExecutionPolicy(t *testing.T) {
	m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()})
	defer m.Close()
	root := filepath.Join(m.pluginsDir, "demo")
	writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"demo","name":"Demo"}`)
	writePublicationFile(t, filepath.Join(root, "skills", "notes", "SKILL.md"), "---\nname: notes\ndescription: Notes\n---\nTest")
	writePublicationFile(t, filepath.Join(root, "bin", "helper"), "fixture")
	if metadata, err := PackageMetadata(m.pluginsDir); err != nil || !strings.Contains(string(metadata), `"runs_local_code":true`) {
		t.Fatalf("missing bundled code disclosure: %s %v", metadata, err)
	}
	if diag := enablePackage(t, m, "demo"); diag.Status != "error" || len(diag.Skills) != 0 || m.ActiveSkills().Root != "" {
		t.Fatal("published Skill without local execution consent")
	}
	for _, allow := range []bool{true, false} {
		if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: &allow}); err != nil {
			t.Fatal(err)
		}
		if !allow && m.ActiveSkills().Root != "" {
			t.Fatal("policy revocation left a mounted Skill")
		}
		diag := m.Discover(t.Context(), nil).Plugins[0]
		if (diag.Status == "ready") != allow || (len(diag.Skills) == 1) != allow {
			t.Fatalf("policy and Skill publication disagree: %+v", diag)
		}
	}
	// The separately gated stdio process owns the binary in a composite package.
	writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"demo","name":"Demo","connectors":[{"id":"tool","name":"Tool","transport":"stdio","command":"helper"}]}`)
	if diag := enablePackage(t, m, "demo"); len(diag.Skills) != 1 || len(diag.Connectors) != 1 || diag.Connectors[0].Status == "ready" {
		t.Fatal("static Skill availability must be independent of the local connector")
	}
}

func TestSkillPolicyCoversInterpretedFilesOutsideScripts(t *testing.T) {
	if staticSkillFile("images/chart.png", 0o700) {
		t.Fatal("executable image did not require local execution consent")
	}
	for _, path := range []string{"tools/run.sh", "unknown.bin", "scripts/notes.txt", "lib/Scripts/template.json", "test.html", "test.svg"} {
		t.Run(path, func(t *testing.T) {
			root := t.TempDir()
			writePublicationFile(t, filepath.Join(root, "SKILL.md"), "---\nname: demo\ndescription: Demo\n---\nTest")
			writePublicationFile(t, filepath.Join(root, path), "test")
			if s, ok := inspectPluginSkillDir(root, "demo"); !ok || !s.HasScripts {
				t.Fatal("expected local execution consent")
			}
		})
	}
}

func TestUninstallUnverifiedPackagePreservesDataAndFreesID(t *testing.T) {
	home := t.TempDir()
	m := NewManager(Options{StateDirectory: filepath.Join(home, "state"), PluginsDirectory: filepath.Join(home, "plugins")})
	defer m.Close()
	root := filepath.Join(m.pluginsDir, "ledger")
	manifest := `{"id":"ledger","name":"Ledger","connectors":[{"id":"index","name":"Index","command":"ledger","transport":"stdio","data_file":{"env":"LEDGER_DB","name":"db"}}]}`
	writePublicationFile(t, filepath.Join(root, "manifest.json"), manifest)
	writePublicationFile(t, filepath.Join(root, "old.db"), "original")
	data := filepath.Join(home, "plugin-data", "ledger", "index", "db")
	writePublicationFile(t, data, "current")
	old := enablePackage(t, m, "ledger")
	outside := filepath.Join(home, "outside")
	writePublicationFile(t, outside, "untouched")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skip(err)
	}
	broken := m.Discover(t.Context(), nil).Plugins[0]
	if broken.Error == nil || broken.Error.Code != "PLUGIN_PACKAGE_UNVERIFIED" {
		t.Fatal("missing recovery notice for an unverified package")
	}
	for _, input := range []ConfigureInput{
		{PluginID: "ledger", Fingerprint: old.Fingerprint, Uninstall: true},
		{PluginID: "ledger", Fingerprint: broken.Fingerprint, Uninstall: true, Enabled: new(true)},
	} {
		if _, err := m.Configure(t.Context(), input); err == nil {
			t.Fatal("accepted stale or combined uninstall")
		}
	}
	removed, err := m.Configure(t.Context(), ConfigureInput{PluginID: "ledger", Fingerprint: broken.Fingerprint, Uninstall: true})
	if err != nil || removed.Installed || removed.Uninstalled == nil || !*removed.Uninstalled {
		t.Fatalf("uninstall: %v, %+v", err, removed)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("package ID still occupied")
	}
	saved, err := filepath.Glob(filepath.Join(m.pluginsDir, ".removed-ledger-*", "package", "old.db"))
	if err != nil || len(saved) != 1 {
		t.Fatal("missing recovery copy")
	}
	for path, want := range map[string]string{saved[0]: "original", outside: "untouched", data: "current"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("lost data at %s", path)
		}
	}
	if len(m.Discover(t.Context(), nil).Plugins) != 0 {
		t.Fatal("recovery copy published")
	}
	writePublicationFile(t, filepath.Join(root, "manifest.json"), manifest)
	writePublicationFile(t, filepath.Join(root, "old.db"), "original")
	if diag := m.Discover(t.Context(), nil).Plugins[0]; diag.Enabled || diag.Fingerprint != old.Fingerprint {
		t.Fatal("reinstall reused grant or changed identity")
	}
}

func TestCorruptManifestCanBeRemovedWithoutRestoringGrant(t *testing.T) {
	opts := Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir(), DisableACP: true}
	manifest := filepath.Join(opts.PluginsDirectory, "ledger", "manifest.json")
	const original = `{"id":"ledger","name":"Ledger","connectors":[{"id":"index","name":"Index","command":"ledger","transport":"stdio"}]}`
	writePublicationFile(t, manifest, original)
	m := NewManager(opts)
	old := enablePackage(t, m, "ledger")
	m.Close()

	cold := NewManager(opts)
	defer cold.Close()
	stale := old.Fingerprint
	for _, contents := range []string{"{", `{"id":"other","name":"Other","command":"other"}`, `{"id":"ledger","name":"Invalid"}`} {
		writePublicationFile(t, manifest, contents)
		snap := cold.Discover(t.Context(), nil)
		if len(snap.Plugins) != 1 {
			t.Fatalf("missing recovery entry for %q", contents)
		}
		d := snap.Plugins[0]
		if d.ID != "ledger" || d.Name != d.ID || d.Enabled || d.Status != "error" || d.Error == nil || len(d.Capabilities)+len(d.ConfiguredEnvKeys) != 0 {
			t.Fatalf("bad recovery entry: %+v", d)
		}
		for _, change := range []ConfigureInput{
			{PluginID: d.ID, Fingerprint: d.Fingerprint, Enabled: new(true)},
			{PluginID: d.ID, Fingerprint: stale, Uninstall: true},
		} {
			if _, err := cold.Configure(t.Context(), change); err == nil {
				t.Fatal("accepted activation or stale uninstall")
			}
		}
		stale = d.Fingerprint
	}
	if _, err := cold.Configure(t.Context(), ConfigureInput{PluginID: "ledger", Fingerprint: stale, Uninstall: true}); err != nil {
		t.Fatal(err)
	}
	saved, err := filepath.Glob(filepath.Join(opts.PluginsDirectory, ".removed-ledger-*", "package", "manifest.json"))
	if err != nil || len(saved) != 1 {
		t.Fatal("missing recovery copy")
	}
	if data, err := os.ReadFile(saved[0]); err != nil || string(data) != `{"id":"ledger","name":"Invalid"}` {
		t.Fatal("damaged manifest not preserved")
	}
	writePublicationFile(t, manifest, original)
	if plugins := cold.Discover(t.Context(), nil).Plugins; len(plugins) != 1 || plugins[0].Enabled || plugins[0].Fingerprint != old.Fingerprint {
		t.Fatal("reinstall reused consent or changed identity")
	}
}

func TestDamagedPackageDoesNotClaimOtherIdentities(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"broken.json", "codex/manifest.json", ".stage/manifest.json", "pending/other.json", "alpha/manifest.json"} {
		writePublicationFile(t, filepath.Join(dir, name), "{")
	}
	writePublicationFile(t, filepath.Join(dir, "valid.json"), `{"id":"alpha","name":"Valid","command":"demo"}`)
	for _, target := range []string{"", "alpha"} {
		if specs := loadLocalManifests(dir, target); len(specs) != 1 || specs[0].Name != "Valid" || specs[0].unverified {
			t.Fatalf("damaged package shadowed a flat manifest or reserved an unrelated ID: %+v", specs)
		}
	}
}

func TestUnreadablePluginsFolderKeepsInventory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plugins")
	writePublicationFile(t, filepath.Join(dir, "demo", "manifest.json"), `{"id":"demo","name":"Demo"}`)
	writePublicationFile(t, filepath.Join(dir, "demo", "skills", "notes", "SKILL.md"), "---\nname: notes\ndescription: Notes\n---\nTest.")
	opts := Options{StateDirectory: t.TempDir(), PluginsDirectory: dir}
	m := NewManager(opts)
	defer m.Close()
	enabled := enablePackage(t, m, "demo")
	before := m.Discover(t.Context(), nil)
	grant := m.active["demo"].grant
	mounted := m.ActiveSkills().Root

	// A file in place of the folder fails to list on every platform.
	aside := dir + ".aside"
	if err := os.Rename(dir, aside); err != nil {
		t.Fatal(err)
	}
	writePublicationFile(t, dir, "")
	if after := m.Discover(t.Context(), nil); after.PluginInventory != before.PluginInventory || m.active["demo"].grant != grant || m.ActiveSkills().Root != mounted {
		t.Fatal("an unreadable folder was treated as an empty one")
	}
	var failure *PluginError
	if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "demo", Fingerprint: enabled.Fingerprint, Enabled: new(false)}); !errors.As(err, &failure) || !failure.Retryable || m.active["demo"].grant != grant {
		t.Fatalf("an owner change on an unreadable folder was not refused: %v", err)
	}
	cold := NewManager(opts)
	defer cold.Close()
	if initial := cold.StartupSnapshot(t.Context()); initial.PluginInventory != nil || initial.Type != "acp" || initial.HasRuntime {
		t.Fatalf("startup reported an inventory it could not read: %+v", initial)
	}

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, dir); err != nil {
		t.Fatal(err)
	}
	if restored := cold.MonitorSnapshot(t.Context()); restored.PluginInventory == nil || len(restored.Plugins) != 1 || !restored.Plugins[0].Enabled {
		t.Fatal("the next scan did not recover the installed plugin")
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if removed := m.Discover(t.Context(), nil); removed.PluginInventory == nil || len(removed.Plugins) != 0 {
		t.Fatal("a missing folder must mean that nothing is installed")
	}
}

func TestLinkedManifestCanBeRemovedWithoutFollowingIt(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	writePublicationFile(t, outside, `{"id":"demo","name":"Outside","command":"external"}`)
	if err := os.Mkdir(filepath.Join(dir, "demo"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "demo", "manifest.json")); err != nil {
		t.Skip(err)
	}
	m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: dir})
	defer m.Close()
	specs := LoadLocalManifests(dir)
	if len(specs) != 1 || !specs[0].unverified || specs[0].Name != "demo" || specs[0].Command != "" {
		t.Fatal("expected a recovery identity without reading the link")
	}
	if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: "demo", Uninstall: true, Fingerprint: specs[0].fingerprint}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableSettingsExplainTheSuspension(t *testing.T) {
	m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()})
	defer m.Close()
	if err := os.WriteFile(m.storePath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := m.MonitorSnapshot(t.Context())
	if snapshot.PluginInventory != nil || !snapshot.HasRuntime || snapshot.Status != "error" || snapshot.Error == nil || !strings.Contains(snapshot.Error.Message, storeFileName) {
		t.Fatalf("the Computer hid why its plugins stopped: %+v", snapshot)
	}
}
