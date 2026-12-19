package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWorkBuddyLoginURLValidation(t *testing.T) {
	frame := func(raw string) acpFrame {
		params, err := json.Marshal(map[string]string{"authUrl": raw})
		if err != nil {
			t.Fatal(err)
		}
		return acpFrame{Method: "_codebuddy.ai/authUrl", Params: params}
	}
	valid := "https://www.workbuddy.cn/login?platform=workbuddy&state=test-state&version=2.176.0"
	if got, ok := workBuddyLoginURL(frame(valid)); !ok || got != valid {
		t.Fatalf("official WorkBuddy URL rejected: got=%q ok=%v", got, ok)
	}
	for _, raw := range []string{
		"https://evil.example/login?platform=workbuddy&state=test-state",
		"https://www.workbuddy.cn.evil.example/login?platform=workbuddy&state=test-state",
		"https://www.workbuddy.cn:444/login?platform=workbuddy&state=test-state",
		"https://user@www.workbuddy.cn/login?platform=workbuddy&state=test-state",
		"http://www.workbuddy.cn/login?platform=workbuddy&state=test-state",
		"https://www.workbuddy.cn/other?platform=workbuddy&state=test-state",
		"https://www.workbuddy.cn/login?platform=workbuddy",
		"https://www.workbuddy.cn/login?platform=other&state=test-state",
		"https://www.workbuddy.cn/login?platform=workbuddy&state=one&state=two",
		valid + "#fragment",
	} {
		if got, ok := workBuddyLoginURL(frame(raw)); ok {
			t.Fatalf("unsafe WorkBuddy URL accepted: %q", got)
		}
	}
	other := frame(valid)
	other.Method = "session/update"
	if _, ok := workBuddyLoginURL(other); ok {
		t.Fatal("unrelated ACP notification must not open a browser")
	}
}

func TestWorkBuddyBrowserInvocationAndCancellation(t *testing.T) {
	target := "https://www.workbuddy.cn/login?platform=workbuddy&state=test-state"
	inv, args, err := workBuddyBrowserInvocation("windows", `D:\Windows`, target)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Program != filepath.Join(`D:\Windows`, "System32", "rundll32.exe") || len(args) != 2 || args[1] != target {
		t.Fatalf("Windows browser invocation = %q %q", inv.Program, args)
	}
	fallback, _, err := workBuddyBrowserInvocation("windows", "", target)
	if err != nil || fallback.Program != filepath.Join(`C:\Windows`, "System32", "rundll32.exe") {
		t.Fatalf("Windows SYSTEMROOT fallback = %q, err=%v", fallback.Program, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := openWorkBuddyLoginPage(ctx, target); err != context.Canceled {
		t.Fatalf("cancelled browser launch error = %v, want context.Canceled", err)
	}
}

func TestWorkBuddyAuthenticationHookIsCuratedOnly(t *testing.T) {
	workbuddy := newExternalACPRuntime(Profile{HarnessID: "workbuddy"}).(*acpRuntime)
	if workbuddy.dialect.OpenCall == nil {
		t.Fatal("curated WorkBuddy runtime is missing authentication")
	}
	generic := newExternalACPRuntime(Profile{HarnessID: "other-acp"}).(*acpRuntime)
	if generic.dialect.OpenCall != nil {
		t.Fatal("generic local ACP harness must not inherit WorkBuddy browser authentication")
	}
}

func TestACPDialectResidencyRequirements(t *testing.T) {
	loadOnly := acpCapabilities{LoadSession: true}
	generic := &acpDialect{}
	if !generic.supportsResidency(loadOnly) {
		t.Fatal("standard loadSession must support generic ACP residency")
	}
	warm := &acpDialect{WarmPrestart: func(context.Context, *acpProcess, map[string]string, string) error { return nil }}
	if warm.supportsResidency(loadOnly) {
		t.Fatal("WarmPrestart dialect must still require session/list and session/resume")
	}
	promptRefresh := &acpDialect{PrepareSessionParams: func(map[string]any, string, bool) {}}
	if promptRefresh.supportsResidency(loadOnly) {
		t.Fatal("system-prompt refresh dialect must still require session/list and session/resume")
	}
	listResume := acpCapabilities{SessionList: true, SessionResume: true}
	for name, dialect := range map[string]*acpDialect{"generic": generic, "warm": warm, "prompt": promptRefresh} {
		if !dialect.supportsResidency(listResume) {
			t.Fatalf("%s dialect rejected list+resume capabilities", name)
		}
	}
	if generic.supportsResidency(acpCapabilities{}) {
		t.Fatal("generic ACP residency must require a recovery capability")
	}
}

func TestWorkBuddyProbeAuthenticationIsSilentUnlessInteractive(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	recordFile := filepath.Join(t.TempDir(), "probe.jsonl")
	inv := profileInvocation(exe, nil, map[string]string{
		stdACPFakeEnv:       "workbuddy",
		stdACPFakeRecordEnv: recordFile,
	})
	originalOpen := workBuddyBrowserOpen
	browserOpens := 0
	browserOpened := make(chan struct{}, 1)
	var browserMu sync.Mutex
	workBuddyBrowserOpen = func(_ context.Context, _ string) error {
		browserMu.Lock()
		browserOpens++
		browserMu.Unlock()
		select {
		case browserOpened <- struct{}{}:
		default:
		}
		return nil
	}
	t.Cleanup(func() { workBuddyBrowserOpen = originalOpen })
	silentInv := profileInvocation(exe, nil, map[string]string{stdACPFakeEnv: "workbuddy-silent"})
	silent, err := ProbeACPCatalog(t.Context(), silentInv, ACPProbeOptions{
		ProviderID: "workbuddy", DisplayName: "WorkBuddy", TempBase: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if silent.AuthenticationRequired || len(silent.Models.Models) != 2 {
		t.Fatalf("silently authenticated WorkBuddy probe = %+v", silent)
	}
	background, err := ProbeACPCatalog(t.Context(), inv, ACPProbeOptions{
		ProviderID: "workbuddy", DisplayName: "WorkBuddy", TempBase: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !background.AuthenticationRequired || len(background.Models.Models) != 0 {
		t.Fatalf("background WorkBuddy probe = %+v, want authentication required", background)
	}
	browserMu.Lock()
	opensAfterBackground := browserOpens
	browserMu.Unlock()
	if opensAfterBackground != 0 {
		t.Fatal("background WorkBuddy discovery opened a browser")
	}

	interactive, err := ProbeACPCatalog(t.Context(), inv, ACPProbeOptions{
		ProviderID: "workbuddy", DisplayName: "WorkBuddy", TempBase: t.TempDir(),
		InteractiveWorkBuddyAuth: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-browserOpened:
	case <-time.After(time.Second):
		t.Fatal("interactive WorkBuddy browser opener was not called")
	}
	browserMu.Lock()
	opens := browserOpens
	browserMu.Unlock()
	if interactive.AuthenticationRequired || len(interactive.Models.Models) != 2 || opens != 1 {
		t.Fatalf("interactive WorkBuddy probe = %+v, browser opens = %d", interactive, opens)
	}
	recorded, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(recorded), `"method":"authenticate"`) != 2 {
		t.Fatalf("both probes must authenticate; record:\n%s", recorded)
	}
}

func TestWorkBuddyExternalRuntimeLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	withResidentCap(t, acpExternalResidents, DefaultResidentCap)
	t.Cleanup(func() { _, _ = acpExternalResidents.invalidateAll("test_cleanup", nil) })

	workDir := t.TempDir()
	recordFile := filepath.Join(t.TempDir(), "workbuddy.jsonl")
	pidFile := filepath.Join(t.TempDir(), "pid.txt")
	profile := Profile{
		Program:     exe,
		HarnessID:   "workbuddy",
		HarnessName: "WorkBuddy",
		HarnessArgs: []string{"--serve", "--acp", "--acp-transport", "stdio"},
		ContextKey:  "workbuddy-context",
		AgentID:     "agent-workbuddy",
		Env: map[string]string{
			stdACPFakeEnv:       "workbuddy-silent",
			stdACPFakeRecordEnv: recordFile,
			stdACPFakePIDEnv:    pidFile,
		},
	}
	rt := newExternalACPRuntime(profile)
	run1, err := rt.Start(t.Context(), "Hello WorkBuddy", RunSpec{Dir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	_, out1 := drainAgy(t, run1)
	if out1.Status != statusCompleted || out1.SessionID != "std-sess-1" || out1.ExitConfirmed || out1.ExitUnconfirmed {
		t.Fatalf("first WorkBuddy outcome = %+v", out1)
	}
	pid1, _ := os.ReadFile(pidFile)

	run2, err := rt.Start(t.Context(), "Follow up", RunSpec{Dir: workDir, ResumeID: out1.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	_, out2 := drainAgy(t, run2)
	if out2.Status != statusCompleted || out2.ExitConfirmed || out2.ExitUnconfirmed {
		t.Fatalf("warm WorkBuddy outcome = %+v", out2)
	}
	pid2, _ := os.ReadFile(pidFile)
	if string(pid1) == "" || string(pid1) != string(pid2) {
		t.Fatalf("WorkBuddy resident was not reused: pid1=%q pid2=%q", pid1, pid2)
	}
	if err := StopParkedExternalACPResidents("workbuddy", "test_cold_resume"); err != nil {
		t.Fatal(err)
	}
	run3, err := rt.Start(t.Context(), "After restart", RunSpec{Dir: workDir, ResumeID: out1.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	_, out3 := drainAgy(t, run3)
	if out3.Status != statusCompleted || out3.SessionID != out1.SessionID || out3.ResumeRefused {
		t.Fatalf("cold WorkBuddy resume outcome = %+v", out3)
	}
	cancelProfile := profile
	cancelProfile.ContextKey = "workbuddy-cancel"
	cancelRT := newExternalACPRuntime(cancelProfile)
	cancelCtx, cancelRun := context.WithCancel(t.Context())
	canceling, err := cancelRT.Start(cancelCtx, "cancel-me", RunSpec{Dir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		recorded, _ := os.ReadFile(recordFile)
		if strings.Contains(string(recorded), "cancel-me") {
			break
		}
		select {
		case _, ok := <-canceling.Events:
			if !ok {
				outcome := <-canceling.Outcome
				t.Fatalf("cancellable WorkBuddy run ended before prompt: %+v", outcome)
			}
		default:
		}
		if time.Now().After(deadline) {
			recorded, _ := os.ReadFile(recordFile)
			t.Fatalf("fake WorkBuddy did not receive cancellable prompt; record:\n%s", recorded)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancelRun()
	_, cancelOutcome := drainAgy(t, canceling)
	if cancelOutcome.Status != statusAborted || !cancelOutcome.ExitConfirmed {
		t.Fatalf("cancelled WorkBuddy outcome = %+v", cancelOutcome)
	}

	recorded, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(recorded)
	if strings.Count(text, `"method":"authenticate"`) != 3 {
		t.Fatalf("authenticate calls = %d, want 3\n%s", strings.Count(text, `"method":"authenticate"`), text)
	}
	if strings.Count(text, `"method":"session/load"`) != 1 {
		t.Fatalf("session/load calls = %d, want 1\n%s", strings.Count(text, `"method":"session/load"`), text)
	}
	if strings.Count(text, `"method":"session/cancel"`) != 1 {
		t.Fatalf("session/cancel calls = %d, want 1\n%s", strings.Count(text, `"method":"session/cancel"`), text)
	}
	if strings.Contains(text, `"method":"session/close"`) {
		t.Fatal("WorkBuddy runtime called unsupported session/close")
	}
}

func TestWorkBuddyRuntimeRejectsBrowserAuthWithoutOpening(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	originalOpen := workBuddyBrowserOpen
	opens := 0
	var mu sync.Mutex
	workBuddyBrowserOpen = func(_ context.Context, _ string) error {
		mu.Lock()
		opens++
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { workBuddyBrowserOpen = originalOpen })
	profile := Profile{
		Program:     exe,
		HarnessID:   "workbuddy",
		HarnessName: "WorkBuddy",
		ContextKey:  "workbuddy-browser-refused",
		Env:         map[string]string{stdACPFakeEnv: "workbuddy"},
	}
	run, err := newExternalACPRuntime(profile).Start(t.Context(), "Hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainAgy(t, run)
	if outcome.Status != statusFailed || outcome.FailureCode != "authentication_required" || !outcome.ExitConfirmed {
		t.Fatalf("browser-required WorkBuddy outcome = %+v", outcome)
	}
	mu.Lock()
	defer mu.Unlock()
	if opens != 0 {
		t.Fatal("Room Run opened a WorkBuddy browser login")
	}
}

func TestWorkBuddyExternalRuntimeAuthenticationFailure(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile := Profile{
		Program:     exe,
		HarnessID:   "workbuddy",
		HarnessName: "WorkBuddy",
		ContextKey:  "workbuddy-auth-error",
		Env:         map[string]string{stdACPFakeEnv: "workbuddy-auth-error"},
	}
	run, err := newExternalACPRuntime(profile).Start(t.Context(), "Hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainAgy(t, run)
	if outcome.Status != statusFailed || outcome.FailureCode != "authentication_required" || !outcome.ExitConfirmed {
		t.Fatalf("authentication failure outcome = %+v", outcome)
	}
}
