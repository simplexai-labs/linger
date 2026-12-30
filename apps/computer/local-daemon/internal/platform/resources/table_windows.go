//go:build windows

package resources

import (
	"context"
	"errors"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var memoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// PROCESS_MEMORY_COUNTERS uses SIZE_T for both working set and pool values.
type memoryCounters struct {
	size, faults  uint32
	peak, working uintptr
	rest          [6]uintptr
}

func ticks(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
func readBirth(pid uint64) uint64 {
	return windowsCounter(windows.ProcessEntry32{ProcessID: uint32(pid)}).birth
}

func windowsCounter(entry windows.ProcessEntry32) counter {
	c := counter{pid: uint64(entry.ProcessID), parent: uint64(entry.ParentProcessID), threads: uint64(entry.Threads)}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
	if err != nil {
		c.reason = failureReason(err)
		return c
	}
	defer windows.CloseHandle(h)
	var born, exit, kernel, user windows.Filetime
	if err = windows.GetProcessTimes(h, &born, &exit, &kernel, &user); err != nil {
		c.reason = failureReason(err)
		return c
	}
	c.birth = ticks(born)
	c.cpu = time.Duration(ticks(kernel)+ticks(user)) * 100 * time.Nanosecond
	var m memoryCounters
	m.size = uint32(unsafe.Sizeof(m))
	if ok, _, err := memoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.size)); ok == 0 {
		c.reason = failureReason(err)
		return c
	}
	c.rss = uint64(m.working)
	return c
}

func readTable(ctx context.Context) (map[uint64]counter, error) {
	// Toolhelp supplies ancestry separately from GetProcessTimes. Ignore
	// launches newer than the enumeration so a recycled PID cannot inherit it.
	var cutoff windows.Filetime
	windows.GetSystemTimeAsFileTime(&cutoff)
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	rows := make(map[uint64]counter)
	for err = windows.Process32First(h, &entry); err == nil; err = windows.Process32Next(h, &entry) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if entry.ProcessID == 0 {
			continue
		}
		row := windowsCounter(entry)
		if row.birth > ticks(cutoff) {
			row = counter{pid: row.pid, reason: "partial_failure"}
		}
		rows[row.pid] = row
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return rows, nil
}
