//go:build linux

package resources

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

func readBirth(pid uint64) uint64 { c, _ := linuxCounter(pid); return c.birth }

func linuxCounter(pid uint64) (counter, error) {
	b, err := os.ReadFile("/proc/" + strconv.FormatUint(pid, 10) + "/stat")
	if err != nil {
		return counter{pid: pid}, err
	}
	return parseStat(pid, string(b))
}

func parseStat(pid uint64, stat string) (counter, error) {
	c := counter{pid: pid}
	// Field two can contain spaces, parentheses and newlines.
	i := strings.LastIndexByte(stat, ')')
	fields := strings.Fields(stat[i+1:])
	if i < 0 || len(fields) < 22 {
		return c, errors.New("incomplete process counters")
	}
	var values [6]uint64
	for k, n := range []int{1, 11, 12, 17, 19, 21} {
		v, err := strconv.ParseUint(fields[n], 10, 64)
		if err != nil {
			return c, err
		}
		values[k] = v
	}
	c.parent, c.threads, c.birth = values[0], values[3], values[4]
	// Linux exports user and system ticks in USER_HZ (100 on amd64 and arm64).
	c.cpu = time.Duration(values[1]+values[2]) * (time.Second / 100)
	c.rss = values[5] * uint64(os.Getpagesize())
	return c, nil
}

func readTable(ctx context.Context) (map[uint64]counter, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	rows := make(map[uint64]counter)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil || id == 0 {
			continue
		}
		c, err := linuxCounter(id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			c.reason = failureReason(err)
		}
		rows[id] = c
	}
	return rows, nil
}
