//go:build darwin

package resources

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func birthOf(k unix.KinfoProc) uint64 { return uint64(k.Proc.P_starttime.Nano()) }
func readBirth(pid uint64) uint64 {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil {
		return 0
	}
	return birthOf(*k)
}

func readTable(ctx context.Context) (map[uint64]counter, error) {
	before, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	// Request numeric columns only. Recheck birth after ps to fence PID reuse.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command("/bin/ps", "-axo", "pid=,time=,rss=")
	cmd.Env = []string{"LC_ALL=C"}
	data, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	rows := map[uint64]counter{}
	for _, k := range before {
		if k.Proc.P_pid <= 0 {
			continue
		}
		id := uint64(k.Proc.P_pid)
		rows[id] = counter{pid: id, parent: uint64(k.Eproc.Ppid), birth: birthOf(k), reason: "permission_denied"}
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		id, err := strconv.ParseUint(fields[0], 10, 32)
		if err != nil {
			continue
		}
		c, ok := rows[id]
		if !ok {
			continue
		}
		rss, err := strconv.ParseUint(fields[2], 10, 64)
		cpu, valid := parseCPU(fields[1])
		if err != nil || !valid || rss == 0 {
			continue
		}
		c.cpu, c.rss, c.reason = cpu, rss*1024, ""
		rows[id] = c
	}
	after, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	result := map[uint64]counter{}
	for _, k := range after {
		id := uint64(k.Proc.P_pid)
		if c, ok := rows[id]; ok && c.birth == birthOf(k) {
			result[id] = c
		}
	}
	return result, nil
}

func parseCPU(s string) (time.Duration, bool) {
	var seconds float64
	for _, part := range strings.Split(s, ":") {
		n, err := strconv.ParseFloat(part, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		seconds = seconds*60 + n
	}
	return time.Duration(seconds * float64(time.Second)), true
}
