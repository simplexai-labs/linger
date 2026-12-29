//go:build !windows

package plugins

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// The fake package managers check what they receive, because a wrong flag or a
// leaked variable would otherwise only show up against a real registry.
const fakePNPM = `#!/bin/sh
set -eu
echo $$ >> "$HOME/installs"
line="$*"
while test "$1" != --dir; do shift; done
stage="$2"
for need in --ignore-workspace --config.node-linker=hoisted --ignore-scripts --save-exact --reporter=ndjson; do
  case "$line" in *"$need"*) ;; *) echo "missing $need" >&2; exit 1 ;; esac
done
case "$line" in *fetch-timeout*) echo "older versions refuse this flag" >&2; exit 1 ;; esac
test "$pnpm_config_fetch_timeout" = 0
test "$HTTPS_PROXY" = http://127.0.0.1:3200
test -z "${ALL_PROXY:-}${SERVICE_TOKEN:-}"
echo '{"name":"pnpm:stats","added":1}'
echo '{"name":"pnpm:fetching-progress","packageId":"agent","size":400,"status":"started"}'
echo '{"name":"pnpm:fetching-progress","packageId":"agent","downloaded":100,"status":"in_progress"}'
while ! test -f "$HOME/answer"; do /bin/sleep 0.02; done
read -r answer < "$HOME/answer"
/bin/rm -f "$HOME/answer"
/bin/mkdir -p "$stage/node_modules/.bin" "$stage/node_modules/@studio/agent" "$stage/node_modules/dependency"
if test "$answer" = refuse; then
  echo '{"name":"pnpm","level":"error","err":{"message":"registry unavailable"}}'
  exit 1
fi
/bin/cat "$stage/package.json" > "$HOME/approved"
echo '{"scripts":{"postinstall":"fetch"}}' > "$stage/node_modules/@studio/agent/package.json"
echo '{"scripts":{"postinstall":"other"}}' > "$stage/node_modules/dependency/package.json"
echo '#!/bin/sh' > "$stage/node_modules/.bin/agent"
/bin/chmod 700 "$stage/node_modules/.bin/agent"
`

const fakeNPM = `#!/bin/sh
set -eu
echo "$*" >> "$HOME/npm-calls"
test "$1" = rebuild
case "$TMPDIR" in "$HOME"/plugins/.install-agent.*) ;; *) exit 1 ;; esac
echo partial > "$TMPDIR/download"
echo program > "$3/node_modules/@studio/agent/program"
`

func newInstallFixture(t *testing.T) *signInFixture {
	t.Helper()
	f := &signInFixture{T: t, home: t.TempDir()}
	f.put("pnpm", fakePNPM)
	f.put("npm", fakeNPM)
	f.put("plugins/agent/manifest.json", `{"id":"agent","name":"Agent","command":"agent","npm_package":"@studio/agent@1.2.3"}`)
	f.options = Options{
		StateDirectory: filepath.Join(f.home, "state"), PluginsDirectory: filepath.Join(f.home, "plugins"), TempBase: f.home,
		Environment: func() map[string]string {
			return map[string]string{
				"HOME": f.home, "PATH": f.home, "HTTPS_PROXY": "http://127.0.0.1:3200",
				"ALL_PROXY": "http://user:example@localhost", "SERVICE_TOKEN": "private",
			}
		},
	}
	f.m = NewManager(f.options)
	t.Cleanup(f.m.Close)
	f.configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(true)})
	f.fp = consent(t, f.m, "agent")
	return f
}

func (f *signInFixture) install(start bool) *wire.PluginInstall {
	f.Helper()
	return f.configure(ConfigureInput{PluginID: "agent", Fingerprint: f.fp, Install: &start}).Install
}

// until rescans after a change, as the daemon's monitor does.
func (f *signInFixture) until(what string, done func(wire.PluginDiagnostic) bool) wire.PluginDiagnostic {
	f.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		diag := f.m.MonitorSnapshot(f.Context()).Plugins[0]
		if done(diag) {
			return diag
		}
		if time.Now().After(deadline) {
			f.Fatalf("expected %s, got %+v %+v", what, diag, diag.Install)
		}
	}
}

func (f *signInFixture) installs(count int) []string {
	f.Helper()
	var pids []string
	f.until(strconv.Itoa(count)+" started installs", func(wire.PluginDiagnostic) bool {
		raw, _ := os.ReadFile(filepath.Join(f.home, "installs"))
		pids = strings.Fields(string(raw))
		return len(pids) == count
	})
	return pids
}

// noStages waits for cleanup, which follows the published result.
func (f *signInFixture) noStages() {
	f.Helper()
	f.until("no staging folder", func(wire.PluginDiagnostic) bool {
		stages, _ := filepath.Glob(filepath.Join(f.home, "plugins", ".install-*"))
		return len(stages) == 0
	})
}

func TestOwnerInstallsPluginPrograms(t *testing.T) {
	f := newInstallFixture(t)
	if got := f.m.Discover(t.Context(), nil).Plugins[0]; got.Installed || got.Install == nil || got.Install.State != "available" || got.Install.Packages[0] != "@studio/agent@1.2.3" {
		t.Fatalf("nothing to install in %+v", got)
	}
	receipt, err := InstallationDigest(f.options.PluginsDirectory, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.install(true); got.State != "installing" {
		t.Fatalf("install did not start: %+v", got)
	}
	f.installs(1)
	// A second request joins the running install.
	f.install(true)
	f.until("download progress", func(d wire.PluginDiagnostic) bool {
		p := d.Install.Progress
		return p != nil && p.Completed == 100 && p.Total != nil && *p.Total == 400
	})
	if len(f.installs(1)) != 1 {
		t.Fatal("started twice")
	}
	f.put("answer", "finish\n")
	got := f.until("installed", func(d wire.PluginDiagnostic) bool { return d.Install == nil })
	if !got.Installed || got.Enabled || got.Fingerprint == f.fp {
		t.Fatalf("unexpected result %+v", got)
	}
	f.noStages()
	if entries, _ := os.ReadDir(filepath.Join(f.home, "plugins", "agent", "runtime")); len(entries) != 2 {
		t.Fatalf("unexpected files %v", entries)
	}
	if _, err := os.Stat(filepath.Join(f.home, "plugins/agent/runtime/node_modules/@studio/agent/program")); err != nil {
		t.Fatal("the package's install script did not run", err)
	}
	// Only the package that the plugin names may run a script.
	approved, _ := os.ReadFile(filepath.Join(f.home, "approved"))
	calls, _ := os.ReadFile(filepath.Join(f.home, "npm-calls"))
	if !strings.Contains(string(approved), `"allowScripts":{"@studio/agent":true}`) || !strings.HasSuffix(string(calls), "-- @studio/agent@1.2.3\n") || strings.Count(string(calls), "\n") != 1 {
		t.Fatalf("unexpected scripts: %s %s", approved, calls)
	}
	// The programs are Linger's addition, not an edit of the published package.
	if after, err := InstallationDigest(f.options.PluginsDirectory, "agent"); err != nil || after != receipt {
		t.Fatal("the package looks modified", err)
	}
}

func TestInstallFailureCanBeRetried(t *testing.T) {
	f := newInstallFixture(t)
	f.m.Discover(t.Context(), nil)
	// Without npm the reason from pnpm is the useful one.
	if err := os.Remove(filepath.Join(f.home, "npm")); err != nil {
		t.Fatal(err)
	}
	f.install(true)
	f.put("answer", "refuse\n")
	got := f.until("failure", func(d wire.PluginDiagnostic) bool { return d.Install.State == "failed" })
	if got.Install.Message != "registry unavailable" || got.Installed || got.Install.Progress != nil {
		t.Fatalf("unexpected failure %+v", got.Install)
	}
	f.noStages()
	f.put("npm", fakeNPM)
	if got := f.install(true); got.State != "installing" || got.Message != "" {
		t.Fatalf("retry did not start: %+v", got)
	}
	f.put("answer", "finish\n")
	f.until("installed", func(d wire.PluginDiagnostic) bool { return d.Installed && d.Install == nil })

	if err := os.Remove(filepath.Join(f.home, "npm")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.home, "pnpm")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.home, "plugins/agent/runtime")); err != nil {
		t.Fatal(err)
	}
	f.fp = f.m.Discover(t.Context(), nil).Plugins[0].Fingerprint
	f.install(true)
	got = f.until("failure", func(d wire.PluginDiagnostic) bool { return d.Install.State == "failed" })
	if got.Install.Message != errNoPackageManager.Message {
		t.Fatalf("unclear reason %q", got.Install.Message)
	}
}

// The cancelled install is still stopping while the next one downloads.
func TestInstallCanRestartRightAfterCancel(t *testing.T) {
	f := newInstallFixture(t)
	f.m.Discover(t.Context(), nil)
	// One processor runs the newest goroutine first, so the cancelled ones are late.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	f.m.writeMu.Lock()
	spec := f.m.active["agent"].spec
	for i := range 21 {
		if err := f.m.install(spec, i%2 == 0, true); err != nil {
			t.Error(err)
		}
	}
	f.m.writeMu.Unlock()
	f.put("answer", "finish\n")
	got := f.until("a result", func(d wire.PluginDiagnostic) bool { return d.Install == nil || d.Install.State == "failed" })
	if !got.Installed {
		t.Fatalf("a cancelled install broke the next one: %+v", got.Install)
	}
	f.noStages()
}

func TestOwnerChangesStopAnInstall(t *testing.T) {
	f := newInstallFixture(t)
	f.m.Discover(t.Context(), nil)
	stopped := func(pid string) {
		t.Helper()
		id, err := strconv.Atoi(pid)
		if err != nil {
			t.Fatal(err)
		}
		f.until("the installer to stop", func(wire.PluginDiagnostic) bool { return syscall.Kill(id, 0) != nil })
	}
	f.install(true)
	first := f.installs(1)[0]
	if got := f.install(false); got.State != "available" {
		t.Fatalf("still running: %+v", got)
	}
	stopped(first)
	f.noStages()

	f.install(true)
	second := f.installs(2)[1]
	f.configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(false)})
	stopped(second)
	if _, err := f.m.Configure(t.Context(), ConfigureInput{PluginID: "agent", Fingerprint: f.fp, Install: new(true)}); err == nil {
		t.Fatal("installed while local execution is off")
	}
	f.configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(true)})
	f.m.Discover(t.Context(), nil)

	// Contents that changed during the download were never reviewed.
	f.install(true)
	f.installs(3)
	f.put("plugins/agent/manifest.json", `{"id":"agent","name":"Other","command":"agent","npm_package":"@studio/agent@1.2.3"}`)
	f.put("answer", "finish\n")
	f.until("refusal", func(d wire.PluginDiagnostic) bool { return d.Install.State == "failed" })
	if _, err := os.Stat(filepath.Join(f.home, "plugins/agent/runtime")); !os.IsNotExist(err) {
		t.Fatal("changed an unreviewed package")
	}
	f.fp = f.m.Discover(t.Context(), nil).Plugins[0].Fingerprint
	f.install(true)
	fourth := f.installs(4)[3]
	f.configure(ConfigureInput{PluginID: "agent", Fingerprint: f.fp, Uninstall: true})
	id, _ := strconv.Atoi(fourth)
	for deadline := time.Now().Add(10 * time.Second); syscall.Kill(id, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("uninstall left the installer running")
		}
	}
}

func TestOfficialPluginInstallsWithTheSwitchOff(t *testing.T) {
	f := newInstallFixture(t)
	writeReceipt(t, filepath.Join(f.home, "plugins", "agent"), officialMarketplace)
	f.fp = consent(t, f.m, "agent")
	f.m.Discover(t.Context(), nil)
	if got := f.install(true); got.State != "installing" {
		t.Fatalf("install did not start: %+v", got)
	}
	f.installs(1)
	f.configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(false)})
	f.put("answer", "finish\n")
	got := f.until("installed", func(d wire.PluginDiagnostic) bool { return d.Install == nil })
	if !got.Installed || got.Enabled || got.AllowUnverified == nil {
		t.Fatalf("unexpected result %+v", got)
	}
	f.installs(1)
}

func TestInstallRefusesUnrelatedRequests(t *testing.T) {
	f := newInstallFixture(t)
	f.m.Discover(t.Context(), nil)
	for name, change := range map[string]func(*ConfigureInput){
		"changed package": func(in *ConfigureInput) { in.Fingerprint = strings.Repeat("0", 64) },
		"no review":       func(in *ConfigureInput) { in.Fingerprint = "" },
		"enabling":        func(in *ConfigureInput) { in.Enabled = new(true) },
		"uninstalling":    func(in *ConfigureInput) { in.Uninstall = true },
		"signing in":      func(in *ConfigureInput) { in.SignIn = new(false) },
		"a connector":     func(in *ConfigureInput) { in.AuthorizeConnector = "chat" },
	} {
		request := ConfigureInput{PluginID: "agent", Fingerprint: f.fp, Install: new(true)}
		change(&request)
		if _, err := f.m.Configure(t.Context(), request); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(f.home, "installs")); !os.IsNotExist(err) {
		t.Fatal("started a refused install")
	}
}

func TestInstallListsEachMissingPackageOnce(t *testing.T) {
	f := newInstallFixture(t)
	f.put("bundled", "#!/bin/sh\n")
	f.put("plugins/agent/manifest.json", `{"id":"agent","name":"Agent","command":"agent","npm_package":"@studio/agent@1.2.3","connectors":[
		{"id":"docs","name":"Docs","transport":"stdio","command":"agent-docs","npm_package":"@studio/agent@1.2.3"},
		{"id":"mail","name":"Mail","transport":"stdio","command":"mail","npm_package":"mail@2.0.0"},
		{"id":"host","name":"Host","transport":"stdio","command":"bundled","npm_package":"bundled@1.0.0"}]}`)
	got := f.m.Discover(t.Context(), nil).Plugins[0]
	if got.Install == nil || !slices.Equal(got.Install.Packages, []string{"@studio/agent@1.2.3", "mail@2.0.0"}) {
		t.Fatalf("unexpected packages %+v", got.Install)
	}
}

// Two programs share one runtime folder, and a program the Computer had when the
// first was installed can disappear later.
func TestInstallKeepsTheOtherPrograms(t *testing.T) {
	f := newInstallFixture(t)
	f.put("pnpm", `#!/bin/sh
set -eu
while test "$1" != --dir; do shift; done
bin="$2/node_modules/.bin"
/bin/mkdir -p "$bin"
while test "$1" != --; do shift; done
shift
for item; do
  name="${item%@*}"
  /bin/mkdir -p "$bin/../$name"
  echo '{}' > "$bin/../$name/package.json"
  echo '#!/bin/sh' > "$bin/${name##*/}"
  /bin/chmod 700 "$bin/${name##*/}"
done
`)
	f.put("mail", "#!/bin/sh\n")
	f.put("plugins/agent/manifest.json", `{"id":"agent","name":"Agent","command":"agent","npm_package":"@studio/agent@1.2.3","connectors":[
		{"id":"mail","name":"Mail","transport":"stdio","command":"mail","npm_package":"mail@2.0.0"}]}`)
	install := func(packages ...string) {
		t.Helper()
		got := f.m.Discover(t.Context(), nil).Plugins[0]
		if got.Install == nil || !slices.Equal(got.Install.Packages, packages) {
			t.Fatalf("got %+v, want to install %v", got.Install, packages)
		}
		f.fp = got.Fingerprint
		f.install(true)
		f.until("installed", func(d wire.PluginDiagnostic) bool { return d.Installed && d.Install == nil })
		f.noStages()
	}
	install("@studio/agent@1.2.3")
	if err := os.Remove(filepath.Join(f.home, "mail")); err != nil {
		t.Fatal(err)
	}
	install("@studio/agent@1.2.3", "mail@2.0.0")
}

// newMixedFixture has a Skill that works before the program is installed.
func newMixedFixture(t *testing.T) *signInFixture {
	t.Helper()
	f := newInstallFixture(t)
	f.put("plugins/agent/manifest.json", `{"id":"agent","name":"Agent","command":"agent","npm_package":"@studio/agent@1.2.3","allowed_env":[{"key":"TOKEN","label":"Token","secret":true}]}`)
	f.put("plugins/agent/skills/notes/SKILL.md", "---\nname: notes\ndescription: Notes\n---\nHi\n")
	f.fp = consent(t, f.m, "agent")
	f.m.Discover(t.Context(), nil)
	f.configure(ConfigureInput{PluginID: "agent", Fingerprint: f.fp, Enabled: new(true), EnvEntries: []wire.PluginEnvEntry{{Key: "TOKEN", Value: "saved"}}})
	return f
}

func TestInstallKeepsTheGrant(t *testing.T) {
	f := newMixedFixture(t)
	f.install(true)
	f.installs(1)
	f.put("answer", "finish\n")
	got := f.until("installed", func(d wire.PluginDiagnostic) bool { return d.Install == nil })
	if !got.Installed || !got.Enabled || !slices.Equal(got.ConfiguredEnvKeys, []string{"TOKEN"}) || len(got.Skills) != 1 {
		t.Fatalf("lost the grant: %+v", got)
	}
	// The credentials are sealed to the new contents, not only cached.
	restarted := NewManager(f.options)
	t.Cleanup(restarted.Close)
	if state, err := restarted.readStore(); err != nil || state.Plugins["agent"].Env["TOKEN"] != "saved" {
		t.Fatalf("lost the credentials after a restart: %v", err)
	}
	// Only the approved install keeps it. Any later change needs a new review.
	f.put("plugins/agent/runtime/node_modules/.bin/agent", "#!/bin/sh\nexit 1\n")
	if got := f.m.Discover(t.Context(), nil).Plugins[0]; got.Enabled || len(got.ConfiguredEnvKeys) != 0 {
		t.Fatalf("a changed program inherited the grant: %+v", got)
	}
}

// A plugin has no grant yet when its owner first installs its programs.
func TestInstallRefusesUnverifiablePrograms(t *testing.T) {
	f := newInstallFixture(t)
	f.m.Discover(t.Context(), nil)
	// The staging folder is gone after the install, so this link breaks.
	f.put("npm", fakeNPM+`/bin/ln -s "$3/node_modules/@studio/agent/program" "$3/node_modules/@studio/agent/link"`+"\n")
	f.install(true)
	f.put("answer", "finish\n")
	got := f.until("a result", func(d wire.PluginDiagnostic) bool { return d.Install == nil || d.Install.State == "failed" })
	if got.Install == nil || got.Install.Message != unverifiablePackageMessage {
		t.Fatalf("accepted programs that cannot be verified: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(f.home, "plugins/agent/runtime")); !os.IsNotExist(err) {
		t.Fatal("left the programs in the package", err)
	}
	f.noStages()
	f.put("npm", fakeNPM)
	f.install(true)
	f.put("answer", "finish\n")
	if got := f.until("installed", func(d wire.PluginDiagnostic) bool { return d.Install == nil }); !got.Installed || got.Enabled {
		t.Fatalf("could not retry: %+v", got)
	}
}

func TestFailedInstallKeepsProgramsAndGrant(t *testing.T) {
	const program = "plugins/agent/runtime/node_modules/.bin/agent"
	for name, prepare := range map[string]func(f *signInFixture) string{
		"nothing to move": func(*signInFixture) string { return "" },
		"unverifiable programs": func(f *signInFixture) string {
			f.put("stage/agent/runtime/node_modules/.bin/agent", "#!/bin/sh\n")
			if err := os.Symlink(f.home, filepath.Join(f.home, "stage/agent/runtime/outside")); err != nil {
				f.Fatal(err)
			}
			return unverifiablePackageMessage
		},
		"locked credentials": func(f *signInFixture) string {
			f.put("stage/agent/runtime/node_modules/.bin/agent", "#!/bin/sh\n")
			f.m.wrappingKey, f.m.vaultUnavailable = nil, true
			return lockedCredentialsError().Message
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMixedFixture(t)
			f.put(program, "#!/bin/sh\necho previous\n")
			f.put("stage/tmp", "")
			f.fp = consent(t, f.m, "agent")
			f.configure(ConfigureInput{PluginID: "agent", Fingerprint: f.fp, Enabled: new(true), EnvEntries: []wire.PluginEnvEntry{{Key: "TOKEN", Value: "saved"}}})
			saved, err := os.ReadFile(f.m.storePath())
			if err != nil {
				t.Fatal(err)
			}
			spec, want := LoadLocalManifests(f.options.PluginsDirectory)[0], prepare(f)
			f.m.writeMu.Lock()
			err = f.m.adoptRuntime(spec, filepath.Join(f.home, "stage"))
			f.m.writeMu.Unlock()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v, want %q", err, want)
			}
			if raw, err := os.ReadFile(filepath.Join(f.home, program)); err != nil || !strings.Contains(string(raw), "previous") || consent(t, f.m, "agent") != f.fp {
				t.Fatal("changed the working programs", err)
			}
			if after, err := os.ReadFile(f.m.storePath()); err != nil || !bytes.Equal(after, saved) {
				t.Fatal("changed the grant", err)
			}
		})
	}
}

func TestHostProgramNeedsNoInstall(t *testing.T) {
	f := newInstallFixture(t)
	f.put("agent", "#!/bin/sh\n")
	if got := f.m.Discover(t.Context(), nil).Plugins[0]; !got.Installed || got.Install != nil {
		t.Fatalf("offered to install a program that exists: %+v", got)
	}
	if got := f.install(true); got != nil {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(f.home, "installs")); !os.IsNotExist(err) {
		t.Fatal("downloaded a program that exists")
	}
}

// pnpm starts a few downloads at a time, so a percentage of the files seen so
// far drops whenever a large one starts.
func TestPnpmDownloadTotalWaitsForEveryPackage(t *testing.T) {
	downloads := &pnpmDownloads{size: map[string]uint64{}, done: map[string]uint64{}}
	started := func(id string, size int) string {
		return fmt.Sprintf(`{"name":"pnpm:fetching-progress","packageId":%q,"size":%d,"status":"started"}`, id, size)
	}
	received := func(id string, size int) string {
		return fmt.Sprintf(`{"name":"pnpm:fetching-progress","packageId":%q,"downloaded":%d,"status":"in_progress"}`, id, size)
	}
	fetched := func(id string) string {
		return fmt.Sprintf(`{"name":"pnpm:progress","packageId":%q,"status":"fetched"}`, id)
	}
	const imported = `{"name":"pnpm:progress","status":"imported"}`
	for _, step := range []struct {
		event            string
		completed, total uint64
	}{
		{`{"name":"pnpm:stats","added":4}`, 0, 0},
		{`{"name":"pnpm:stats","removed":0}`, 0, 0},
		{started("small", 10), 0, 0},
		{fetched("small"), 10, 0},
		// One download can fill two folders, and a cached package needs none.
		{imported, 10, 0},
		{imported, 10, 0},
		{imported, 10, 0},
		{started("large", 90), 10, 100},
		{received("large", 40), 50, 100},
		{fetched("large"), 100, 100},
		{imported, 100, 100},
	} {
		if _, err := io.WriteString(downloads, step.event+"\n"); err != nil {
			t.Fatal(err)
		}
		got, _ := downloads.progress()
		var total uint64
		if got.Total != nil {
			total = *got.Total
		}
		if got.Completed != step.completed || total != step.total {
			t.Fatalf("after %s: %d of %d, want %d of %d", step.event, got.Completed, total, step.completed, step.total)
		}
	}
	// Without the size of one file the total stays unknown.
	_, _ = io.WriteString(downloads, started("unsized", 0)+"\n"+received("unsized", 5)+"\n")
	if got, _ := downloads.progress(); got.Completed != 105 || got.Total != nil {
		t.Fatalf("unexpected progress %+v", got)
	}
}

func TestInstallProgressOnlyMovesForward(t *testing.T) {
	bytes := func(completed uint64) wire.RuntimeSetupProgress {
		return wire.RuntimeSetupProgress{Completed: completed}
	}
	of := func(completed, total uint64) wire.RuntimeSetupProgress {
		return wire.RuntimeSetupProgress{Completed: completed, Total: &total}
	}
	for _, step := range []struct {
		name             string
		last, next, want wire.RuntimeSetupProgress
		forward          bool
	}{
		{"nothing yet", bytes(0), bytes(0), bytes(0), false},
		{"more bytes", bytes(10), bytes(20), bytes(20), true},
		{"the total becomes known", bytes(20), of(30, 100), of(30, 100), true},
		{"a download restarts", of(60, 100), of(40, 100), of(40, 100), false},
		{"the last download ends", of(60, 100), of(100, 100), of(100, 100), true},
		{"a small package was complete at once", bytes(0), of(10, 10), bytes(10), true},
		{"its script then downloads the program", bytes(10), bytes(500), bytes(500), true},
		{"the script deletes the archive", bytes(500), bytes(300), bytes(300), false},
	} {
		if got, forward := advanceProgress(step.last, step.next); forward != step.forward || !reflect.DeepEqual(got, step.want) {
			t.Errorf("%s: got %+v %t", step.name, got, forward)
		}
	}
}
