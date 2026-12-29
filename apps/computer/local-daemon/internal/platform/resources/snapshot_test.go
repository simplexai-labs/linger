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
		rows[pid] = counter{pid: pid, reason: failureReason(&os.PathError{Op: "read", Path: "private-data", Err: err})}
	}
	shot := s.project(time.Now(), rows, &Registry{}, Activity{}, self)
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
