//go:build !windows

package harnessdescriptor

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestLoadDirSkipsFIFOAndSymlinkWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	goodPath := filepath.Join(dir, "good.json")
	if err := os.WriteFile(goodPath, []byte(`{"id":"good-acp","name":"Good ACP","protocol":"acp","command":"good-acp"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(dir, "evil.json")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo failed: %v", err)
	}
	symlinkPath := filepath.Join(dir, "link.json")
	if err := os.Symlink(goodPath, symlinkPath); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}

	done := make(chan LoadResult, 1)
	go func() {
		done <- LoadDirWithLogger(dir, nil)
	}()

	var res LoadResult
	select {
	case res = <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("LoadDir hung while opening FIFO evil.json")
	}

	if len(res.Descriptors) != 1 || res.Descriptors[0].ID != "good-acp" {
		t.Fatalf("expected only good-acp descriptor, got %+v", res.Descriptors)
	}
	warnings := map[string]string{}
	for _, w := range res.Warnings {
		warnings[w.File] = w.Code
	}
	if warnings["evil.json"] != WarnFileUnsafe {
		t.Fatalf("expected WarnFileUnsafe for FIFO evil.json, got %+v", res.Warnings)
	}
	if warnings["link.json"] != WarnFileUnsafe {
		t.Fatalf("expected WarnFileUnsafe for symlink link.json, got %+v", res.Warnings)
	}
}

func TestLoadDirSkipsWorldWritableDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "harnesses")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "good.json"), []byte(`{"id":"good-acp","name":"Good ACP","protocol":"acp","command":"good-acp"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res := LoadDirWithLogger(dir, nil)
	if len(res.Descriptors) != 0 {
		t.Fatalf("world-writable directory should load 0 descriptors, got %+v", res.Descriptors)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Code != WarnDirInvalid {
		t.Fatalf("expected WarnDirInvalid for world-writable dir, got %+v", res.Warnings)
	}
}
