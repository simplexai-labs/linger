package daemon

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
)

const (
	auditGenesisHash = "0000000000000000000000000000000000000000000000000000000000000000"
	maxAuditReadLine = 64 * 1024
)

// AuditLog maintains an append-only, tamper-evident SHA-256 hash-chained JSONL
// log of security-relevant privileged helper events. Plaintext credentials and
// keystroke contents are never written to this log.
type AuditLog struct {
	path string

	mu       sync.Mutex
	lastSeq  int64
	lastHash string
	now      func() time.Time
}

// OpenAuditLog opens or creates the hash-chained audit file at path.
func OpenAuditLog(path string, now func() time.Time) (*AuditLog, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("audit log path is required")
	}
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create audit log dir: %w", err)
	}
	a := &AuditLog{
		path:     path,
		lastHash: auditGenesisHash,
		now:      now,
	}
	if entries, _, err := a.readAllLocked(); err == nil && len(entries) > 0 {
		last := entries[len(entries)-1]
		a.lastSeq = last.Seq
		a.lastHash = last.EntryHash
	}
	return a, nil
}

// Record appends one hash-chained event to the audit log.
func (a *AuditLog) Record(entry ipc.AuditEntry) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	entry.Seq = a.lastSeq + 1
	if entry.Timestamp.IsZero() {
		entry.Timestamp = a.now().UTC()
	} else {
		entry.Timestamp = entry.Timestamp.UTC()
	}
	entry.PrevHash = a.lastHash
	entry.EntryHash = computeAuditHash(entry)

	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	a.lastSeq = entry.Seq
	a.lastHash = entry.EntryHash
	return nil
}

// ReadTail reads and verifies the full hash chain and returns up to limit newest entries.
func (a *AuditLog) ReadTail(limit int) (ipc.AuditPage, error) {
	if a == nil {
		return ipc.AuditPage{Items: []ipc.AuditEntry{}, ChainValid: true}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	entries, valid, err := a.readAllLocked()
	if err != nil {
		return ipc.AuditPage{}, err
	}
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	// Present newest first for Settings audit viewer.
	reversed := make([]ipc.AuditEntry, len(entries))
	for i := range entries {
		reversed[i] = entries[len(entries)-1-i]
	}
	return ipc.AuditPage{Items: reversed, ChainValid: valid}, nil
}

func (a *AuditLog) readAllLocked() ([]ipc.AuditEntry, bool, error) {
	f, err := os.Open(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return []ipc.AuditEntry{}, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	var (
		entries  []ipc.AuditEntry
		prevHash = auditGenesisHash
		prevSeq  int64
		valid    = true
	)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), maxAuditReadLine)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e ipc.AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			valid = false
			continue
		}
		expectedHash := computeAuditHash(e)
		if e.Seq != prevSeq+1 || e.PrevHash != prevHash || e.EntryHash != expectedHash {
			valid = false
		}
		prevSeq = e.Seq
		prevHash = e.EntryHash
		entries = append(entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	return entries, valid, nil
}

func computeAuditHash(e ipc.AuditEntry) string {
	pidStr := ""
	if e.CallerPID != nil {
		pidStr = strconv.Itoa(*e.CallerPID)
	}
	parts := []string{
		e.PrevHash,
		strconv.FormatInt(e.Seq, 10),
		e.Timestamp.UTC().Format(time.RFC3339Nano),
		e.Event,
		e.PhoneID,
		e.PhoneName,
		e.SessionID,
		e.DesktopContext,
		e.Reason,
		pidStr,
		e.CallerPath,
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(sum[:])
}
