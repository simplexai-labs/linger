package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const installReportInterval = 2 * time.Second

// npmProgram is a command the plugin starts and the package that provides it.
type npmProgram struct{ command, npmPackage string }

// programsToInstall is empty unless a program is missing. An install replaces
// the runtime folder, so it then also lists the programs that folder provides.
// A flat manifest has no folder of its own to install into.
func (spec Spec) programsToInstall(env map[string]string) []npmProgram {
	if filepath.Base(spec.sourcePath) != spec.ID {
		return nil
	}
	var programs []npmProgram
	missing := false
	installed := filepath.Join(spec.sourcePath, runtimeFolder) + string(filepath.Separator)
	add := func(command, npmPackage string) {
		if npmPackage == "" {
			return
		}
		entry, path, _ := spec.findCommandExecutable(command, env)
		if path == "" || strings.HasPrefix(entry, installed) {
			programs = append(programs, npmProgram{command, npmPackage})
			missing = missing || path == ""
		}
	}
	add(spec.Command, spec.NPMPackage)
	for _, c := range spec.Connectors {
		add(c.Command, c.NPMPackage)
	}
	if !missing {
		return nil
	}
	return programs
}

func npmPackages(programs []npmProgram) []string {
	packages := make([]string, 0, len(programs))
	for _, p := range programs {
		if !slices.Contains(packages, p.npmPackage) {
			packages = append(packages, p.npmPackage)
		}
	}
	return packages
}

// installJob is one owner-approved install of a reviewed package. writeMu
// guards its fields.
type installJob struct {
	fingerprint string
	cancel      context.CancelFunc
	progress    *wire.RuntimeSetupProgress
	failure     string
}

func (m *Manager) installState(p resolvedPlugin) *wire.PluginInstall {
	if len(p.toInstall) == 0 {
		return nil
	}
	state := &wire.PluginInstall{State: "available", Packages: npmPackages(p.toInstall)}
	if job := m.installs[p.spec.ID]; job != nil {
		state.State, state.Progress = "installing", job.progress
		if job.failure != "" {
			state.State, state.Progress, state.Message = "failed", nil, job.failure
		}
	}
	return state
}

// install starts or cancels downloading the plugin's programs. The caller
// holds writeMu and has matched the reviewed fingerprint.
func (m *Manager) install(spec Spec, start, allow bool) error {
	p, job := m.active[spec.ID], m.installs[spec.ID]
	switch {
	case !start:
		if job != nil {
			job.cancel()
			delete(m.installs, spec.ID)
		}
	case !spec.mayRunLocally(allow):
		return &PluginError{Code: CodeInvalidConfig, Message: localExecutionDisabled}
	case len(p.toInstall) > 0 && (job == nil || job.failure != ""):
		ctx, cancel := context.WithCancel(context.Background())
		job = &installJob{fingerprint: spec.fingerprint, cancel: cancel}
		m.installs[spec.ID] = job
		// Listed before this job has a folder. A cancelled job that is still
		// stopping then never removes the folder of the one that follows it.
		go m.runInstall(ctx, job, spec, p.toInstall, m.installStages(spec.ID))
	}
	return nil
}

func (m *Manager) runInstall(ctx context.Context, job *installJob, spec Spec, programs []npmProgram, leftovers []string) {
	defer job.cancel()
	// Cancelling removes the job before its process has stopped.
	update := func(change func()) {
		m.writeMu.Lock()
		current := m.installs[spec.ID] == job
		if current {
			change()
			m.publishAttempt(spec.ID)
		}
		m.writeMu.Unlock()
		if current && m.onChanged != nil {
			m.onChanged(context.Background())
		}
	}
	for _, stage := range leftovers {
		_ = os.RemoveAll(stage)
	}
	// The staging folder stays outside the package, whose contents the owner
	// reviewed, and on the same volume, so one rename completes the install.
	stage, err := os.MkdirTemp(m.pluginsDir, ".install-"+spec.ID+".*")
	if err == nil {
		defer os.RemoveAll(stage)
		err = m.installPrograms(ctx, stage, spec, programs, func(progress *wire.RuntimeSetupProgress) {
			update(func() { job.progress = progress })
		})
	}
	update(func() {
		if err == nil {
			err = m.adoptRuntime(spec, stage)
		}
		if err != nil {
			job.failure = clipString(redact.Text(err.Error()), 500)
			slog.Warn("local_plugin.install_failed", "plugin_id", spec.ID, "error", redact.Text(err.Error()))
			return
		}
		// The new contents have another fingerprint. The scan that this change
		// requests publishes them, which ends the job.
		m.mutationSeq++
		m.lastScan = time.Time{}
		slog.Info("local_plugin.installed", "plugin_id", spec.ID, "npm_packages", npmPackages(programs))
	})
}

// installStages lists the staging folders of one plugin. Plugin IDs have no dot,
// so the pattern matches no other.
func (m *Manager) installStages(id string) []string {
	stages, _ := filepath.Glob(filepath.Join(m.pluginsDir, ".install-"+id+".*"))
	return stages
}

// adoptRuntime moves the staged programs into the package, unless anything
// else in it changed since the owner approved the install. The owner approved
// these programs too, so the grant and its credentials stay. A failure leaves
// the previous programs and the grant as they were. The caller holds writeMu.
func (m *Manager) adoptRuntime(spec Spec, stage string) error {
	state, err := m.loadGrants()
	if err != nil {
		return err
	}
	if entry := state.Plugins[spec.ID]; entry.Fingerprint == spec.fingerprint && entry.locked != nil {
		return lockedCredentialsError()
	}
	reviewed, err := hashTree(spec.sourcePath, installationContents)
	if err != nil || !spec.matchesFingerprint() {
		return errors.New(changedPackageMessage)
	}
	target := filepath.Join(spec.sourcePath, runtimeFolder)
	staged, previous := filepath.Join(stage, spec.ID, runtimeFolder), filepath.Join(stage, "previous")
	if err := privatefs.ReplaceFile(target, previous); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	err = privatefs.ReplaceFile(staged, target)
	if err == nil {
		if err = m.acceptRuntime(state, spec, reviewed); err != nil {
			_ = privatefs.ReplaceFile(target, staged)
		}
	}
	if err != nil {
		_ = privatefs.ReplaceFile(previous, target)
	}
	return err
}

// acceptRuntime verifies the package with its installed programs, then binds a
// stored grant to these contents. The rest must still be what the owner reviewed.
func (m *Manager) acceptRuntime(state storedState, spec Spec, reviewed string) error {
	installed := Spec{ID: spec.ID, sourcePath: spec.sourcePath}
	if err := installed.verifyPackage(context.Background(), Spec{}, packageCheck{}); err != nil {
		return errors.New(unverifiablePackageMessage)
	}
	if current, err := hashTree(spec.sourcePath, installationContents); err != nil || current != reviewed {
		return errors.New(changedPackageMessage)
	}
	if entry := state.Plugins[spec.ID]; entry.Fingerprint == spec.fingerprint {
		entry.Fingerprint = installed.fingerprint
		state.Plugins[spec.ID] = entry
		if err := m.writeStore(state); err != nil {
			return err
		}
	}
	m.recordChecks(m.readChecks(), installed)
	return nil
}

// installPrograms fills <stage>/<id>/runtime. It sets no time limit, because a
// large program can take long on a slow connection. The package managers end
// downloads that stop receiving data, and the owner can cancel.
func (m *Manager) installPrograms(ctx context.Context, stage string, spec Spec, programs []npmProgram, report func(*wire.RuntimeSetupProgress)) error {
	staged := Spec{ID: spec.ID, sourcePath: filepath.Join(stage, spec.ID)}
	dir, temp := filepath.Join(staged.sourcePath, runtimeFolder), filepath.Join(stage, "tmp")
	for _, path := range []string{dir, temp} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
	}
	packages := npmPackages(programs)
	// npm 12 runs no install script without this. It cannot confirm the
	// version of a package that pnpm installed, so approve by name.
	allowed := make(map[string]bool, len(packages))
	for _, item := range packages {
		allowed[npmPackageName(item)] = true
	}
	manifest, err := json.Marshal(map[string]any{"name": "linger-plugin-runtime", "private": true, "allowScripts": allowed})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), manifest, 0o600); err != nil {
		return err
	}
	env := m.runtimeEnvironment(m.baseEnvironment())
	// Install scripts often download to the temporary folder first. Keeping it
	// here counts those bytes as progress and leaves nothing behind.
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		env[key] = temp
	}

	downloads := &pnpmDownloads{size: map[string]uint64{}, done: map[string]uint64{}}
	var last wire.RuntimeSetupProgress
	reportUntil := func(stopped <-chan struct{}) {
		ticker := time.NewTicker(installReportInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-ticker.C:
			}
			next, downloading := downloads.progress()
			if !downloading {
				next.Completed = folderSize(filepath.Join(dir, "node_modules")) + folderSize(temp)
			}
			if next, forward := advanceProgress(last, next); forward {
				last = next
				report(&next)
			}
		}
	}

	run := func(manager string, env map[string]string, output *pnpmDownloads, args ...string) error {
		_, program, _ := provider.ResolvePluginExecutable(manager, env)
		if program == "" {
			return errNoPackageManager
		}
		inv := native.NewInvocation(program, nil).WithEnvironment(env)
		cmd := exec.Command(inv.Program, inv.Args(args...)...)
		stderr := &process.TailWriter{Limit: 600}
		cmd.Env, cmd.Dir, cmd.Stderr = inv.Env, dir, stderr
		if output != nil {
			cmd.Stdout = output
		}
		stopped := make(chan struct{})
		var reports sync.WaitGroup
		reports.Go(func() { reportUntil(stopped) })
		err := process.Run(ctx, cmd, 5*time.Second)
		// Windows cannot remove or move a folder that is still being measured.
		close(stopped)
		reports.Wait()
		if err == nil || ctx.Err() != nil {
			return err
		}
		if output != nil && output.failure != "" {
			return errors.New(output.failure)
		}
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return errors.New(detail)
		}
		return err
	}
	pnpmEnv := maps.Clone(env)
	// pnpm 11 restarts any file that takes over a minute, so a slow connection
	// never finishes a large one. It still ends downloads that stop receiving
	// data. Older versions only do the latter and must keep their limit. They
	// ignore this variable but not the matching flag.
	pnpmEnv["pnpm_config_fetch_timeout"] = "0"
	err = run("pnpm", pnpmEnv, downloads, append([]string{
		"add", "--reporter=ndjson", "--prefer-offline", "--ignore-workspace",
		// The entire folder moves after install. Absolute junctions would point into staging.
		"--config.node-linker=hoisted",
		"--dir", dir, "--ignore-scripts", "--save-exact", "--",
	}, packages...)...)
	if err != nil && ctx.Err() == nil {
		pnpmErr := err
		downloads.reset()
		if err := os.RemoveAll(filepath.Join(dir, "node_modules")); err != nil {
			return err
		}
		err = run("npm", env, nil, append([]string{
			"install", "--prefix", dir, "--no-audit", "--no-fund", "--loglevel=error", "--ignore-scripts", "--save-exact", "--",
		}, packages...)...)
		if errors.Is(err, errNoPackageManager) {
			err = pnpmErr
		}
	}
	if err != nil {
		return err
	}

	// Many Agents fetch their program in an install script. Without it they
	// download on first launch, which changes the package the owner approved.
	// Only the packages the plugin names run theirs, never a dependency.
	var scripted []string
	for _, item := range packages {
		var installed struct {
			Scripts struct{ Preinstall, Install, Postinstall string }
		}
		raw, err := os.ReadFile(filepath.Join(dir, "node_modules", filepath.FromSlash(npmPackageName(item)), "package.json"))
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &installed); err != nil {
			return err
		}
		if installed.Scripts.Preinstall+installed.Scripts.Install+installed.Scripts.Postinstall != "" {
			scripted = append(scripted, item)
		}
	}
	if len(scripted) > 0 {
		downloads.reset()
		if err := run("npm", env, nil, append([]string{
			"rebuild", "--prefix", dir, "--loglevel=error", "--ignore-scripts=false", "--",
		}, scripted...)...); err != nil {
			return err
		}
	}
	for _, item := range programs {
		if _, path, _ := staged.bundledExecutable(item.command); path == "" {
			return errors.New(item.npmPackage + " did not provide the command " + item.command + ".")
		}
	}
	return nil
}

var errNoPackageManager = &PluginError{Code: CodeProbeFailed, Message: "Install Node.js with npm on this Computer, then try again."}

func npmPackageName(item string) string { return item[:strings.LastIndex(item, "@")] }

func folderSize(root string) uint64 {
	var size uint64
	// Files come and go while an install runs.
	_ = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				size += uint64(info.Size())
			}
		}
		return nil
	})
	return size
}

// advanceProgress returns what to show after last, or false when next is not a
// step forward: a retried download starts over, and install scripts delete what
// they unpacked.
func advanceProgress(last, next wire.RuntimeSetupProgress) (wire.RuntimeSetupProgress, bool) {
	// A small package is often complete before its first report, while its
	// install script still has the actual program to download. Do not open
	// with 100%.
	if last.Total == nil && next.Total != nil && next.Completed == *next.Total {
		next.Total = nil
	}
	return next, next.Completed > last.Completed
}

// pnpmDownloads reads pnpm's JSON event lines.
type pnpmDownloads struct {
	mu         sync.Mutex
	line       []byte
	size, done map[string]uint64
	failure    string
	// pnpm announces how many packages it will add, but the size of each only
	// when its download starts. The total is final once every package is either
	// downloading or imported.
	added, fetched, imported int
	totalKnown               bool
}

func (d *pnpmDownloads) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.line = append(d.line, p...)
	for {
		line, rest, found := bytes.Cut(d.line, []byte("\n"))
		if !found {
			return len(p), nil
		}
		var event struct {
			Name, Status, Level, PackageID string
			Size, Downloaded               uint64
			Added                          int
			Err                            struct{ Message string }
		}
		if json.Unmarshal(line, &event) == nil {
			switch {
			case event.Level == "error" && event.Err.Message != "":
				d.failure = event.Err.Message
			case event.Name == "pnpm:fetching-progress" && event.Status == "started":
				d.size[event.PackageID], d.done[event.PackageID] = event.Size, 0
			case event.Name == "pnpm:fetching-progress":
				d.done[event.PackageID] = event.Downloaded
			case event.Name == "pnpm:progress" && event.Status == "fetched":
				d.done[event.PackageID] = max(d.done[event.PackageID], d.size[event.PackageID])
				d.fetched++
			case event.Name == "pnpm:progress" && event.Status == "imported":
				d.imported++
			case event.Name == "pnpm:stats" && event.Added > 0:
				d.added = event.Added
			}
			if d.added > 0 && d.imported+len(d.size)-d.fetched >= d.added {
				d.totalKnown = true
			}
		}
		d.line = rest
	}
}

// progress returns the downloaded bytes, with a total once it can no longer
// change. It reports false while pnpm has downloaded nothing.
func (d *pnpmDownloads) progress() (wire.RuntimeSetupProgress, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var completed, total uint64
	known := d.totalKnown
	for id, size := range d.size {
		completed += d.done[id]
		total += size
		// Some registries do not send a size.
		known = known && size > 0
	}
	progress := wire.RuntimeSetupProgress{Completed: completed}
	if known {
		progress.Total = &total
	}
	return progress, len(d.size) > 0
}

func (d *pnpmDownloads) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.size)
	clear(d.done)
	d.added, d.fetched, d.imported, d.totalKnown = 0, 0, 0, false
}
