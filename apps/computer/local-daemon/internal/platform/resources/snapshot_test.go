package resources

import (
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func indexRows(t *testing.T, snapshot wire.ProcessSnapshot) map[uint64]wire.ProcessResource {
	t.Helper()
	rows := map[uint64]wire.ProcessResource{}
	for _, batch := range snapshot.Batches {
		if len(batch.Processes) > 1024 {
			t.Fatal("oversize process batch")
		}
		for _, p := range batch.Processes {
			if _, exists := rows[p.PID]; exists {
				t.Fatalf("duplicate PID %d", p.PID)
			}
			rows[p.PID] = p
		}
	}
	return rows
}

func TestProcessIdentityAndResidentReuse(t *testing.T) {
	const pid = uint64(12345678)
	r := &Registry{roots: map[uint64]*root{pid: {birth: 123, scope: "ctx"}}}
	lease := Lease{r, pid, r.roots[pid]}
	var s Sampler
	now := time.Now()
	active := map[string][]wire.ProcessRun{"ctx": {{RunID: "r", OperationID: "o"}}}
	project := func(birth uint64) wire.ProcessResource {
		now = now.Add(time.Second)
		return indexRows(t, s.project(now, map[uint64]counter{
			pid:     {pid: pid, birth: birth},
			pid + 1: {pid: pid + 1, parent: pid, birth: 456, cpu: time.Duration(now.Unix()) * time.Second},
		}, r, Activity{ByContext: active}, 0))[pid+1]
	}
	if p := project(123); p.CpuPercent != nil || p.Reason != "first_sample" || p.Category != "attributed" {
		t.Fatal(p)
	}
	if p := project(123); p.CpuPercent == nil || *p.CpuPercent != 100 || len(p.Runs) != 1 {
		t.Fatal(p)
	}
	lease.Bind("ctx", true)
	if p := project(123); p.IdleResident == nil || !*p.IdleResident || len(p.Runs) > 0 || p.Category != "shared" {
		t.Fatal(p)
	}
	active["ctx"][0].OperationID = "next"
	lease.Bind("ctx", false)
	if p := project(123); p.CpuPercent != nil || len(p.Runs) != 1 || p.Runs[0].OperationID != "next" {
		t.Fatal(p)
	}
	active["ctx"] = append(active["ctx"], wire.ProcessRun{RunID: "other"})
	if p := project(123); p.Category != "unknown" || len(p.Runs) != 0 {
		t.Fatal(p)
	}
	if p := project(124); p.Category != "unknown" || s.previous[pid].birth != 124 {
		t.Fatal(p)
	}
	r.roots[pid] = &root{birth: 124}
	lease.Release()
	if r.roots[pid] == nil {
		t.Fatal("old exit removed replacement launch")
	}
}

func TestProcessSamplerReadOnlyAndPartialResults(t *testing.T) {
	var s Sampler
	self := uint64(os.Getpid())
	current, err := s.Snapshot(t.Context(), func() Activity { return Activity{} })
	if err != nil {
		t.Fatal(err)
	}
	if p := indexRows(t, current)[self]; p.Category != "shared" || p.Birth == "" || p.RssBytes == nil || *p.RssBytes == 0 || p.CpuPercent != nil {
		t.Fatal(p)
	}
	rows := map[uint64]counter{self: {pid: self, birth: s.previous[self].birth + 1}}
	for i, err := range []error{syscall.EPERM, syscall.EACCES, os.ErrInvalid} {
		pid := self + uint64(i) + 1
		rows[pid] = counter{pid: pid, parent: 4, birth: 123, rss: 4096, reason: failureReason(&os.PathError{Op: "read", Path: "private-data", Err: err})}
	}
	shot := s.project(s.last.Add(time.Second), rows, &Registry{}, Activity{}, self)
	result := indexRows(t, shot)
	if !shot.Partial || result[self].Reason != "generation_changed" || result[self].CpuPercent != nil {
		t.Fatal(result)
	}
	for i, reason := range []string{"permission_denied", "permission_denied", "partial_failure"} {
		p := result[self+uint64(i)+1]
		if p.Reason != reason || p.CpuPercent != nil || p.RssBytes != nil || p.Category != "unknown" {
			t.Fatal(p)
		}
	}
	data, err := json.Marshal(shot)
	if err != nil || strings.Contains(string(data), "private-data") {
		t.Fatal("unsafe row")
	}
	t.Logf("sampled %d batches on this host", len(current.Batches))
}

func TestSameTickProcessIdentity(t *testing.T) {
	now := time.Now()
	rows := map[uint64]counter{10: {pid: 10, birth: 100}, 20: {pid: 20, birth: 200}}
	var s Sampler
	s.project(now, rows, &Registry{}, Activity{}, 0)
	next := map[uint64]counter{10: {pid: 10, birth: 101}, 20: rows[20]}
	result := indexRows(t, s.project(now, next, &Registry{}, Activity{}, 0))
	for pid, want := range map[uint64]string{10: "generation_changed", 20: "first_sample"} {
		if p := result[pid]; p.Reason != want || p.CpuPercent != nil {
			t.Errorf("PID %d at zero elapsed time: got %+v, want %s with no CPU", pid, p, want)
		}
	}
}

func TestProcessParentChains(t *testing.T) {
	rows := map[uint64]counter{
		4:  {pid: 4, reason: "permission_denied"},
		10: {pid: 10, parent: 9, birth: 10},
		20: {pid: 20, parent: 4, birth: 20},
		21: {pid: 21, parent: 20, birth: 21},
		30: {pid: 30, parent: 4, birth: 30},
		31: {pid: 31, parent: 30, birth: 31},
		40: {pid: 40, parent: 41, birth: 40},
		41: {pid: 41, parent: 40, birth: 40},
		50: {pid: 50, parent: 51, birth: 50},
		51: {pid: 51, birth: 51},
		60: {pid: 60, parent: 59, birth: 60},
	}
	roots := map[uint64]root{30: {birth: 30, scope: "ctx"}, 59: {birth: 59, scope: "ctx"}}
	active := Activity{ByContext: map[string][]wire.ProcessRun{"ctx": {{RunID: "run", OperationID: "op"}}}}
	for _, tc := range []struct {
		name       string
		pid        uint64
		goos, want string
	}{
		{"exited parent", 10, "windows", "external"},
		{"protected ancestor", 21, "windows", "external"},
		{"tracked provider", 31, "windows", "attributed"},
		{"cycle", 40, "windows", "unknown"},
		{"reused parent", 50, "windows", "unknown"},
		{"missing tracked parent", 60, "windows", "unknown"},
		{"missing Linux parent", 10, "linux", "unknown"},
		{"protected macOS ancestor", 21, "darwin", "unknown"},
		{"Linux cycle", 40, "linux", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := wire.ProcessResource{PID: tc.pid, Category: "unknown"}
			classify(&row, rows[tc.pid], rows, roots, active, tc.goos)
			if row.Category != tc.want || (len(row.Runs) == 1) != (tc.want == "attributed") {
				t.Errorf("got %+v, want %s", row, tc.want)
			}
		})
	}
}
