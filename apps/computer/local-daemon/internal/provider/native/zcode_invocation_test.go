package native

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestZCodeVersionInvocationDropsAppServer(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows carrier layout")
	}
	inv := ZCodeVersionInvocation(Invocation{Program: "ZCode.exe", Leading: []string{`C:\ZCode\resources\glm\zcode.cjs`, "app-server", "--stdio", "--surface", "terminal"}})
	if len(inv.Leading) != 2 || inv.Leading[0] != `C:\ZCode\resources\glm\zcode.cjs` || inv.Leading[1] != "--version" {
		t.Fatalf("leading = %v", inv.Leading)
	}
}

func TestZCodeLoginInvocationDropsAppServer(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows carrier layout")
	}
	inv, err := RuntimeLoginInvocation("zcode", `C:\ZCode\ZCode.exe`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Leading) != 2 || inv.Leading[0] != `C:\ZCode\resources\glm\zcode.cjs` || inv.Leading[1] != "login" {
		t.Fatalf("leading = %v", inv.Leading)
	}
}

func TestZCodeInvocationResolvesBareProgramFromPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows executable lookup")
	}
	dir := t.TempDir()
	program := filepath.Join(dir, "zcode-path-fixture.exe")
	if err := os.WriteFile(program, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	inv := ZCodeInvocation("zcode-path-fixture.exe", nil)
	if inv.Program != program {
		t.Fatalf("program = %q, want %q", inv.Program, program)
	}
}

func TestZCodeInvocationLeavesPersonalConfigUnsetWhenDefaultMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	inv := ZCodeInvocation("zcode", nil)
	for _, entry := range inv.Env {
		if strings.HasPrefix(entry, "ZCODE_PERSONAL_PROVIDER_CONFIG_FILE=") {
			t.Fatalf("missing default personal config should stay unset: %v", inv.Env)
		}
	}
}
