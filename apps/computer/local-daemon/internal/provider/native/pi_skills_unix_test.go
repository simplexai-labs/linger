//go:build !windows

package native

import (
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
)

func TestReadPiMinimalSkillsSkipsFIFO(t *testing.T) {
	t.Parallel()

	viewsRoot := t.TempDir()
	ws := filepath.Join(viewsRoot, "view-1", "workspace")
	writeSkillFixture(t, ws, "regular", "Regular skill.", time.Time{})

	fifoDir := filepath.Join(ws, ".agents", "skills", "fifo-skill")
	if err := os.MkdirAll(fifoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(fifoDir, "SKILL.md")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo %s: %v", fifoPath, err)
	}

	done := make(chan struct{})
	var readGot, discoveredGot, readFullGot, discoveredFullGot []PiSkillEntry
	go func() {
		defer close(done)
		readGot = ReadPiMinimalSkills(ws)
		discoveredGot = DiscoverCommonMinimalSkills(viewsRoot)
		readFullGot = ReadPiSkills(ws, PiSkillIndexModeFull)
		discoveredFullGot = DiscoverCommonPiSkills(viewsRoot, PiSkillIndexModeFull)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("ReadPiSkills/DiscoverCommonPiSkills hung on FIFO SKILL.md")
	}

	want := []PiSkillEntry{{Name: "regular", Hint: "Regular skill"}}
	if !reflect.DeepEqual(readGot, want) {
		t.Fatalf("ReadPiMinimalSkills = %#v, want %#v", readGot, want)
	}
	if !reflect.DeepEqual(discoveredGot, want) {
		t.Fatalf("DiscoverCommonMinimalSkills = %#v, want %#v", discoveredGot, want)
	}
	wantFull := []PiSkillEntry{{Name: "regular", Hint: "Regular skill."}}
	if !reflect.DeepEqual(readFullGot, wantFull) {
		t.Fatalf("ReadPiSkills(full) = %#v, want %#v", readFullGot, wantFull)
	}
	if !reflect.DeepEqual(discoveredFullGot, wantFull) {
		t.Fatalf("DiscoverCommonPiSkills(full) = %#v, want %#v", discoveredFullGot, wantFull)
	}
}
