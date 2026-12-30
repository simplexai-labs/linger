// Package resources reads process counters on demand. It owns no process handles
// outside a sample and cannot signal a process.
package resources

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type counter struct {
	pid, parent, birth, rss, threads uint64
	cpu                              time.Duration
	reason                           string
	operation                        string
}

// Role distinguishes a dedicated provider launch from shared infrastructure.
type Role uint8

const (
	// Provider can be bound to one execution context.
	Provider Role = iota
	// Daemon coordinates every local operation.
	Daemon
	// Models serves operations using the managed model library.
	Models
	// Tools serves operations with local tool bindings.
	Tools
)

// Activity contains only references for the requesting Computer owner.
type Activity struct {
	ByContext map[string][]wire.ProcessRun
	Shared    map[Role][]wire.ProcessRun
}

type root struct {
	role  Role
	birth uint64
	scope string
	idle  bool
}

// Registry stores only identities captured at launch, never process names or arguments.
type Registry struct {
	mu    sync.Mutex
	roots map[uint64]*root
}

// Host is local to the daemon process. The Computer ID is fenced by the gateway.
var Host Registry

// Lease follows a specific launch through binding, parking, reuse and exit.
type Lease struct {
	registry *Registry
	pid      uint64
	root     *root
}

// Observe records the current generation before the caller starts its waiter.
func (r *Registry) Observe(pid int, role Role) Lease {
	id := uint64(pid)
	entry := &root{role: role, birth: readBirth(id)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.roots == nil {
		r.roots = make(map[uint64]*root)
	}
	r.roots[id] = entry
	return Lease{r, id, entry}
}

// Bind updates a resident before it is made available to the next operation.
func (l Lease) Bind(scope string, idle bool) {
	if l.registry == nil {
		return
	}
	l.registry.mu.Lock()
	defer l.registry.mu.Unlock()
	l.root.scope, l.root.idle = scope, idle
}

// Release cannot remove a new launch that has reused the PID.
func (l Lease) Release() {
	if l.registry == nil {
		return
	}
	l.registry.mu.Lock()
	defer l.registry.mu.Unlock()
	if l.registry.roots[l.pid] == l.root {
		delete(l.registry.roots, l.pid)
	}
}

// Sampler retains one baseline per Computer session. No background polling.
type Sampler struct {
	mu         sync.Mutex
	generation string
	last       time.Time
	previous   map[uint64]counter
}

// Snapshot reads only numeric counters. CPU deltas use Go's monotonic clock.
func (s *Sampler) Snapshot(ctx context.Context, active func() Activity) (wire.ProcessSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return wire.ProcessSnapshot{}, err
	}
	rows, err := readTable(ctx)
	if err != nil {
		return wire.ProcessSnapshot{}, err
	}
	if len(rows) == 0 {
		return wire.ProcessSnapshot{}, errors.New("process counters unavailable")
	}
	return s.project(time.Now(), rows, &Host, active(), uint64(os.Getpid())), nil
}

func (s *Sampler) project(now time.Time, rows map[uint64]counter, registry *Registry, active Activity, self uint64) wire.ProcessSnapshot {
	if s.generation == "" {
		s.generation = uuid.NewString()
	}
	snapshot := wire.ProcessSnapshot{Generation: s.generation, SampledAt: now.UTC().Format(time.RFC3339Nano)}
	registry.mu.Lock()
	roots := make(map[uint64]root, len(registry.roots)+1)
	for id, entry := range registry.roots {
		roots[id] = *entry
	}
	registry.mu.Unlock()
	roots[self] = root{role: Daemon, birth: rows[self].birth}
	ids := make([]uint64, 0, len(rows))
	for id := range rows {
		ids = append(ids, id)
	}
	// Preserve registered roots first if a large host exceeds the frame budget.
	sort.Slice(ids, func(i, j int) bool {
		_, a := roots[ids[i]]
		_, b := roots[ids[j]]
		if a != b {
			return a
		}
		return ids[i] < ids[j]
	})
	elapsed := now.Sub(s.last)
	// The gateway caps each array at 1,024 items and each frame at 65,536
	// JSON nodes. Reserve space for the envelope and batch containers.
	budget := 65000
	// Bound repeated pairs of 128-byte IDs under the 4 MiB frame limit.
	refsLeft := 8000
	for i, id := range ids {
		c := rows[id]
		row := wire.ProcessResource{PID: id, Category: "unknown", Reason: c.reason}
		if c.birth > 0 {
			row.Birth = strconv.FormatUint(c.birth, 10)
		}
		if c.reason != "" || c.birth == 0 {
			if row.Reason == "" {
				row.Reason = "partial_failure"
			}
			snapshot.Partial = true
		} else {
			if p := rows[c.parent]; p.birth > 0 && p.birth <= c.birth && c.parent != id {
				row.ParentPID = &c.parent
			}
			row.RssBytes = &c.rss
			if c.threads > 0 {
				row.Threads = &c.threads
			}
			classify(&row, c, rows, roots, active, runtime.GOOS)
			if len(row.Runs) > 128 {
				row.Runs = row.Runs[:128]
				snapshot.Partial = true
			}
			if row.Category == "attributed" {
				c.operation = row.Runs[0].OperationID
				rows[id] = c
			}
			old, ok := s.previous[id]
			switch {
			case !ok || old.reason != "":
				row.Reason = "first_sample"
			case old.birth != c.birth:
				row.Reason = "generation_changed"
			case elapsed <= 0 || elapsed > time.Minute:
				row.Reason = "first_sample"
			case c.cpu < old.cpu:
				row.Reason = "generation_changed"
			case old.operation != c.operation:
				row.Reason = "first_sample"
			default:
				percent := 100 * float64(c.cpu-old.cpu) / float64(elapsed)
				row.CpuPercent = &percent
			}
		}
		budget -= 8 // object, PID, birth, parent, category, CPU, RSS, threads
		if row.Reason != "" {
			budget--
		}
		if row.IdleResident != nil {
			budget--
		}
		if len(row.Runs) > 0 {
			budget -= 1 + 3*len(row.Runs)
			refsLeft -= len(row.Runs)
		}
		if budget < 0 || refsLeft < 0 {
			snapshot.Partial = true
			break
		}
		if i%1024 == 0 {
			snapshot.Batches = append(snapshot.Batches, wire.ProcessBatch{})
		}
		batch := &snapshot.Batches[len(snapshot.Batches)-1]
		batch.Processes = append(batch.Processes, row)
	}
	s.previous, s.last = rows, now
	return snapshot
}

func classify(row *wire.ProcessResource, c counter, rows map[uint64]counter, roots map[uint64]root, active Activity, goos string) {
	// A missing or younger parent cannot prove ancestry. Never follow an
	// unbounded or cyclic parent chain supplied by a platform snapshot.
	for range 128 {
		if r, ok := roots[c.pid]; ok {
			if r.birth == 0 || r.birth != c.birth {
				return
			}
			row.Category = "shared"
			if r.idle {
				row.IdleResident = &r.idle
				return
			}
			if r.scope == "" {
				if row.PID == c.pid {
					row.Runs = active.Shared[r.role]
				}
				return
			}
			refs := active.ByContext[r.scope]
			if len(refs) == 1 {
				row.Category = "attributed"
				row.Runs = refs
			} else if len(refs) > 1 {
				row.Category = "unknown"
			}
			return
		}
		if c.parent == 0 || c.pid == 1 {
			row.Category = "external"
			return
		}
		p, ok := rows[c.parent]
		if ok && (p.birth > c.birth || p.pid == c.pid) {
			return
		}
		if !ok || p.reason != "" {
			// Windows retains exited parent IDs and often hides system ancestors.
			// A registered parent still needs a matching birth to prove ownership.
			if _, tracked := roots[c.parent]; goos == "windows" && !tracked {
				row.Category = "external"
			}
			return
		}
		if p.birth == 0 {
			return
		}
		c = p
	}
}

func failureReason(err error) string {
	if errors.Is(err, os.ErrPermission) || os.IsPermission(err) {
		return "permission_denied"
	}
	return "partial_failure"
}
