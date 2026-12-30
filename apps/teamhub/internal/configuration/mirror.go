package configuration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func folder(owner string) string { return "configuration/" + hash([]byte(owner))[:20] }

func stage(root string, owner string, f files) (*os.Root, string, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, "", err
	}
	base, err := os.OpenRoot(root)
	if err != nil {
		return nil, "", err
	}
	defer base.Close()
	dir := filepath.FromSlash(folder(owner))
	for _, p := range []string{"configuration", dir} {
		if err = base.Mkdir(p, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
		info, err := base.Lstat(p)
		if err != nil || !info.IsDir() {
			return nil, "", ErrInvalid
		}
	}
	parent, err := base.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	generation := ids.New("snapshot")
	tmp := "." + generation
	if err = parent.Mkdir(tmp, 0700); err != nil {
		_ = parent.Close()
		return nil, "", err
	}
	if err = writeTree(parent, tmp, f); err == nil {
		err = parent.Rename(tmp, generation)
	}
	if err != nil {
		_ = parent.RemoveAll(tmp)
		_ = parent.Close()
		return nil, "", err
	}
	return parent, generation, nil
}

func writeTree(parent *os.Root, generation string, f files) error {
	dir, err := parent.OpenRoot(generation)
	if err != nil {
		return err
	}
	defer dir.Close()
	for path, data := range f {
		if !allowedPath.MatchString(path) {
			return ErrInvalid
		}
		p := filepath.FromSlash(path)
		if err := dir.MkdirAll(filepath.Dir(p), 0700); err != nil {
			return err
		}
		file, err := dir.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(data)
		if err := file.Close(); err != nil {
			return err
		}
		if writeErr != nil {
			return writeErr
		}
		got, err := dir.ReadFile(p)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, data) {
			return ErrInvalid
		}
	}
	return nil
}

func status(m store.ConfigurationMirror, d destination) api.ConfigurationMirror {
	view := api.ConfigurationMirror{FormatVersion: version, LockedRules: []api.ConfigurationDraft{}}
	if m.Generation != "" {
		path := folder(m.OwnerID) + "/" + m.Generation
		view.Folder = &path
		view.LastSyncAt = &m.SyncedAt.Time
		view.AgentCount = int(m.AgentCount)
		view.AutomationCount = int(m.AutomationCount)
	}
	for _, id := range slices.Sorted(maps.Keys(d.Rules)) {
		if !d.Pending[id] {
			continue
		}
		r := d.Rules[id]
		draft := api.ConfigurationDraft{PortableId: id, Name: r.Name, Instruction: r.Instruction, AgentTarget: r.Target, ListenerProvider: r.Provider}
		if target, ok := d.Agents[r.Target]; ok {
			draft.AgentTarget = target.Name
		}
		if r.Target == "another_me" {
			draft.AgentTarget = "Another Me"
		}
		if r.Cadence != nil {
			b, _ := json.Marshal(r.Cadence)
			draft.Schedule = string(b)
		}
		view.LockedRules = append(view.LockedRules, draft)
	}
	return view
}

func currentMirror(ctx context.Context, q *store.Queries, human string) (store.ConfigurationMirror, error) {
	m, err := q.GetConfigurationMirror(ctx, human)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ConfigurationMirror{}, nil
	}
	return m, err
}

// Mirror reads one consistent snapshot. No transaction spans filesystem I/O.
func (s *Service) Mirror(ctx context.Context, tenant, human string, refresh, download bool) (api.ConfigurationExport, error) {
	var result api.ConfigurationExport
	var d destination
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := store.New(tx)
		o, err := owner(ctx, q, tenant, human)
		if err != nil {
			return err
		}
		d, err = read(ctx, q, o)
		if err != nil || refresh {
			return err
		}
		m, err := currentMirror(ctx, q, human)
		result.Mirror = status(m, d)
		return err
	})
	if err != nil || !refresh {
		return result, err
	}
	// Elapsed drafts remain dismissible locally even when they can no
	// longer be transferred to another host.
	portable := d.snapshot
	portable.Rules = maps.Clone(d.Rules)
	now := time.Now()
	maps.DeleteFunc(portable.Rules, func(_ string, r rule) bool {
		return r.Cadence != nil && r.Cadence.RunAt != nil && !r.Cadence.RunAt.After(now)
	})
	f, err := encode(portable)
	if err != nil {
		return result, err
	}
	if download {
		b, err := archive(f)
		if err != nil {
			return result, err
		}
		result.Bundle = base64.StdEncoding.EncodeToString(b)
	}
	parent, name, err := stage(s.root, human, f)
	if err != nil {
		return result, err
	}
	defer parent.Close()
	// Read the predecessor only after the lock, in a fresh READ COMMITTED
	// statement. Each publisher then retires exactly the tree it replaced.
	var old, published store.ConfigurationMirror
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.AcquireAdvisoryTransactionLock(ctx, "configuration:"+human); err != nil {
			return err
		}
		var err error
		old, err = currentMirror(ctx, q, human)
		if err != nil {
			return err
		}
		published, err = q.PublishConfigurationMirror(ctx, store.PublishConfigurationMirrorParams{OwnerID: human, Generation: name, AgentCount: int32(len(portable.Agents)), AutomationCount: int32(len(portable.Rules))})
		return err
	})
	if err != nil {
		// Keep both generations if the outcome of COMMIT is ambiguous.
		if published.Generation == "" {
			_ = parent.RemoveAll(name)
		}
		return result, err
	}
	if old.Generation != "" {
		_ = parent.RemoveAll(old.Generation)
	}
	result.Mirror = status(published, d)
	return result, nil
}
