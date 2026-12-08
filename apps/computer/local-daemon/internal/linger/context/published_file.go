package lingercontext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxPublishedFileBytes   = 50 * 1024 * 1024
	maxPublishedFileEntries = 4096
	maxPublishedFileFolders = 64
)

var errPublishedFileLookupIncomplete = errors.New("published file lookup incomplete")

// PublishedFileLookup names a published version and its source Room. The
// Desktop renderer never supplies a host path.
type PublishedFileLookup struct {
	TenantID  string `json:"tenant_id"`
	RoomID    string `json:"room_id"`
	AgentID   string `json:"agent_id"`
	Filename  string `json:"filename"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

// FindPublishedFile finds one exact file in the Agent's retained output
// folders on this Computer. Ambiguous or incomplete lookups keep download.
func (s *ViewStore) FindPublishedFile(ctx context.Context, lookup PublishedFileLookup) string {
	digest, err := hex.DecodeString(lookup.SHA256)
	if lookup.TenantID == "" || !sharedTaskIDPattern.MatchString(lookup.RoomID) || !sharedTaskIDPattern.MatchString(lookup.AgentID) ||
		lookup.Filename == "" || filepath.Base(lookup.Filename) != lookup.Filename || strings.ContainsAny(lookup.Filename, "/\\:\x00") ||
		len(digest) != sha256.Size || err != nil || lookup.SizeBytes < 0 || lookup.SizeBytes > maxPublishedFileBytes {
		return ""
	}

	directories, err := s.publishedFileDirectories(ctx, lookup)
	if err != nil {
		return ""
	}
	return findPublishedFileInDirectories(ctx, directories, lookup)
}

func (s *ViewStore) publishedFileDirectories(ctx context.Context, lookup PublishedFileLookup) ([]string, error) {
	var directories []string
	room, err := s.roomPlaygroundDirectory(ctx, lookup.TenantID, lookup.AgentID, lookup.RoomID)
	if err == nil {
		directories = append(directories, room)
	} else if !errors.Is(err, ErrPlaygroundFolder) {
		return nil, err
	}
	storage := s.sharedTaskStorage()
	if storage == nil {
		return directories, nil
	}

	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT json_extract(scope_json,'$.task_id')
		FROM shared_task_scopes WHERE json_extract(scope_json,'$.tenant_id')=?
		AND json_extract(scope_json,'$.agent_id')=? AND json_extract(scope_json,'$.origin_room_id')=?
		AND json_extract(scope_json,'$.role')=? LIMIT ?`, lookup.TenantID, lookup.AgentID, lookup.RoomID,
		sharedTaskRoleAlterEgo, maxPublishedFileFolders+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	count := len(directories)
	for rows.Next() {
		var taskID string
		if err := rows.Scan(&taskID); err != nil {
			return nil, err
		}
		count++
		if count > maxPublishedFileFolders || !sharedTaskIDPattern.MatchString(taskID) {
			return nil, errPublishedFileLookupIncomplete
		}
		scope := SharedTaskScope{TenantID: lookup.TenantID, AgentID: lookup.AgentID, OriginRoomID: lookup.RoomID, TaskID: taskID}
		directory, err := storage.retainedTaskDirectory(scope)
		if err != nil {
			if errors.Is(err, ErrPlaygroundFolder) {
				continue
			}
			return nil, err
		}
		directories = append(directories, directory)
	}
	return directories, rows.Err()
}

func findPublishedFileInDirectories(ctx context.Context, directories []string, lookup PublishedFileLookup) string {
	var match string
	remaining := maxPublishedFileEntries
	for _, directory := range directories {
		err := filepath.WalkDir(directory, func(candidate string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			remaining--
			if remaining < 0 || ctx.Err() != nil {
				return errPublishedFileLookupIncomplete
			}
			if entry.IsDir() {
				if candidate != directory && strings.HasPrefix(entry.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() || entry.Name() != lookup.Filename {
				return nil
			}
			relative, err := filepath.Rel(directory, candidate)
			if err != nil {
				return err
			}
			if !publishedFileMatches(directory, relative, lookup) {
				return nil
			}
			if match != "" && match != candidate {
				return errPublishedFileLookupIncomplete
			}
			match = candidate
			return nil
		})
		if err != nil {
			return ""
		}
	}
	return match
}

func publishedFileMatches(directory, relative string, lookup PublishedFileLookup) bool {
	file, err := openContextFile(directory, filepath.ToSlash(relative))
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !singleLink(info) || info.Size() != lookup.SizeBytes {
		return false
	}
	hash := sha256.New()
	read, err := io.Copy(hash, io.LimitReader(file, lookup.SizeBytes+1))
	if err != nil || read != lookup.SizeBytes || hex.EncodeToString(hash.Sum(nil)) != lookup.SHA256 {
		return false
	}
	current, err := os.Lstat(filepath.Join(directory, relative))
	return err == nil && os.SameFile(info, current) && info.ModTime().Equal(current.ModTime()) && info.Size() == current.Size()
}
