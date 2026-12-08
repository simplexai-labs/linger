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
	maxPublishedFileScopes  = 4 * maxPublishedFileFolders
)

var (
	errPublishedFileLookupIncomplete = errors.New("published file lookup incomplete")
	errPublishedFileAmbiguous        = errors.New("published file lookup ambiguous")
)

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

	// A current Room output can be verified without traversing old task scopes.
	room, err := s.roomPlaygroundDirectory(ctx, lookup.TenantID, lookup.AgentID, lookup.RoomID)
	if err == nil {
		match, lookupErr := findPublishedFileInDirectories(ctx, []string{room}, lookup)
		if lookupErr != nil || match != "" {
			return match
		}
	} else if !errors.Is(err, ErrPlaygroundFolder) {
		return ""
	}
	directories, err := s.publishedTaskDirectories(ctx, lookup)
	if err != nil {
		return ""
	}
	match, err := findPublishedFileInDirectories(ctx, directories, lookup)
	if err != nil {
		return ""
	}
	return match
}

func (s *ViewStore) publishedTaskDirectories(ctx context.Context, lookup PublishedFileLookup) ([]string, error) {
	storage := s.sharedTaskStorage()
	if storage == nil {
		return nil, nil
	}

	// Registrations outlive retained folders. Inspect recent registrations and
	// count only folders still present on this Computer.
	rows, err := s.db.QueryContext(ctx, `SELECT json_extract(scope_json,'$.task_id')
		FROM shared_task_scopes WHERE json_extract(scope_json,'$.tenant_id')=?
		AND json_extract(scope_json,'$.agent_id')=? AND json_extract(scope_json,'$.origin_room_id')=?
		AND json_extract(scope_json,'$.role')=?
		GROUP BY json_extract(scope_json,'$.task_id') ORDER BY MAX(rowid) DESC LIMIT ?`,
		lookup.TenantID, lookup.AgentID, lookup.RoomID, sharedTaskRoleAlterEgo, maxPublishedFileScopes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var directories []string
	for len(directories) < maxPublishedFileFolders && rows.Next() {
		var taskID string
		if err := rows.Scan(&taskID); err != nil {
			return nil, err
		}
		if !sharedTaskIDPattern.MatchString(taskID) {
			continue
		}
		scope := SharedTaskScope{TenantID: lookup.TenantID, AgentID: lookup.AgentID, OriginRoomID: lookup.RoomID, TaskID: taskID}
		directory, err := storage.retainedTaskDirectory(scope)
		if errors.Is(err, ErrPlaygroundFolder) {
			continue
		}
		if err != nil {
			return nil, err
		}
		directories = append(directories, directory)
	}
	return directories, rows.Err()
}

func findPublishedFileInDirectories(ctx context.Context, directories []string, lookup PublishedFileLookup) (string, error) {
	var match string
	for _, directory := range directories {
		var found string
		remaining := maxPublishedFileEntries
		err := filepath.WalkDir(directory, func(candidate string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			isDirectory := entry.IsDir()
			if isDirectory && candidate != directory && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			if !isDirectory && (!entry.Type().IsRegular() || entry.Name() != lookup.Filename) {
				return nil
			}
			// Irrelevant filenames do not consume the directory and digest budget.
			remaining--
			if remaining < 0 {
				return errPublishedFileLookupIncomplete
			}
			if isDirectory {
				return nil
			}
			relative, err := filepath.Rel(directory, candidate)
			if err != nil {
				return err
			}
			if !publishedFileMatches(directory, relative, lookup) {
				return nil
			}
			if (found != "" && found != candidate) || (match != "" && match != candidate) {
				return errPublishedFileAmbiguous
			}
			found = candidate
			return nil
		})
		// Do not keep a match from a folder whose walk did not finish.
		if errors.Is(err, errPublishedFileLookupIncomplete) {
			continue
		}
		if err != nil {
			return "", err
		}
		if found != "" {
			match = found
		}
	}
	return match, nil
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
