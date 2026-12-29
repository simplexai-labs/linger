//go:build linux

package resources

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestLinuxProcessCounters(t *testing.T) {
	c, err := parseStat(42, "42 (a ) name\n) R 11 0 0 0 0 0 0 0 0 0 12 8 0 0 0 0 4 0 123 0 5")
	if err != nil || c.parent != 11 || c.cpu != 200*time.Millisecond || c.birth != 123 || c.rss != 5*uint64(os.Getpagesize()) || c.threads != 4 {
		t.Fatal(c, err)
	}
	if _, err := parseStat(42, "42 (incomplete) S 2"); err == nil {
		t.Fatal("invalid stat accepted")
	}
}

// The helper exits on EOF so the test needs no process-control operations.
func TestResourceChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	mb, _ := strconv.Atoi(os.Args[len(os.Args)-1])
	data := make([]byte, mb<<20)
	for i := 0; i < len(data); i += os.Getpagesize() {
		data[i] = 1
	}
	fmt.Println("ready")
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(done) }()
	for {
		select {
		case <-done:
			runtime.KeepAlive(data)
			return
		default:
			for i := 0; i < len(data); i += 4096 {
				data[i]++
			}
			if mb < 32 {
				time.Sleep(2 * time.Millisecond)
			}
		}
	}
}

func launchResourceChild(t *testing.T, mb int) (uint64, func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestResourceChild$", "--", strconv.Itoa(mb))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	finish := func() {
		if cmd.ProcessState == nil {
			_ = input.Close()
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(finish)
	if !bufio.NewScanner(out).Scan() {
		t.Fatal("child failed to become ready")
	}
	return uint64(cmd.Process.Pid), finish
}

func TestLinuxConcurrentProcessResources(t *testing.T) {
	a, finishA := launchResourceChild(t, 48)
	b, _ := launchResourceChild(t, 16)
	shared, _ := launchResourceChild(t, 4)
	// The test supervisor stands outside the daemon. Select the shared child
	// as the daemon root so the other unregistered child is genuinely external.
	external, _ := launchResourceChild(t, 2)
	var registry Registry
	leaseA, leaseB := registry.Observe(int(a), Provider), registry.Observe(int(b), Provider)
	leaseA.Bind("A", false)
	leaseB.Bind("B", false)
	defer leaseB.Release()
	active := map[string][]wire.ProcessRun{"A": {{RunID: "a", OperationID: "op-a"}}, "B": {{RunID: "b", OperationID: "op-b"}}}
	var s Sampler
	sample := func() map[uint64]wire.ProcessResource {
		rows, err := readTable(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rows[0xffffffff] = counter{pid: 0xffffffff, reason: "permission_denied"}
		activity := Activity{ByContext: active, Shared: map[Role][]wire.ProcessRun{Daemon: append(active["A"], active["B"]...)}}
		return indexRows(t, s.project(time.Now(), rows, &registry, activity, shared))
	}
	first := sample()
	if first[a].CpuPercent != nil || first[b].CpuPercent != nil {
		t.Fatal("invented first CPU sample")
	}
	time.Sleep(450 * time.Millisecond)
	rows := sample()
	for pid, category := range map[uint64]string{a: "attributed", b: "attributed", shared: "shared", external: "external", 0xffffffff: "unknown"} {
		if rows[pid].Category != category {
			t.Fatalf("expected %s, got %+v", category, rows[pid])
		}
	}
	if len(rows[shared].Runs) != 2 || len(rows[b].Runs) != 1 || rows[b].Runs[0].RunID != "b" || len(rows[a].Runs) != 1 || rows[a].Runs[0].RunID != "a" {
		t.Fatal("incorrect task links")
	}
	if rows[a].CpuPercent == nil || rows[b].CpuPercent == nil || *rows[a].CpuPercent <= *rows[b].CpuPercent || *rows[a].RssBytes <= *rows[b].RssBytes || *rows[b].RssBytes < 12<<20 {
		t.Fatalf("unexpected ranking: %+v %+v", rows[a], rows[b])
	}
	t.Logf("A %.1f%% %d MiB, B %.1f%% %d MiB, %d unique rows", *rows[a].CpuPercent, *rows[a].RssBytes>>20, *rows[b].CpuPercent, *rows[b].RssBytes>>20, len(rows))
	finishA()
	leaseA.Release()
	delete(active, "A")
	rows = sample()
	if _, ok := rows[a]; ok || len(rows[shared].Runs) != 1 || len(rows[b].Runs) != 1 || rows[b].Runs[0].RunID != "b" {
		t.Fatal("exit did not isolate remaining task")
	}
}
