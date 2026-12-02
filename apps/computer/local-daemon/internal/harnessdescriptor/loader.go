package harnessdescriptor

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Warning records one invalid or skipped custom harness descriptor entry.
type Warning struct {
	File   string `json:"file"`
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// LoadResult holds validated custom harness descriptors and non-fatal warnings
// emitted while reading the Computer-local harness directory.
type LoadResult struct {
	Directory   string
	Descriptors []Descriptor
	Warnings    []Warning
}

// ResolveDir locates the Computer-local user harness descriptor directory from
// environment: LINGER_HARNESS_DIR if set, else <LINGER_HOME>/harnesses if
// LINGER_HOME is set, else <HOME>/.linger/harnesses (using USERPROFILE when
// HOME is empty). Relative paths are rejected with a warning so descriptors
// can never be loaded from a workspace repository or Room.
func ResolveDir(environment map[string]string) (string, *Warning) {
	if raw := strings.TrimSpace(environment["LINGER_HARNESS_DIR"]); raw != "" {
		if !filepath.IsAbs(raw) {
			return "", &Warning{
				File:   HarnessDirEnv,
				Code:   WarnDirInvalid,
				Reason: "LINGER_HARNESS_DIR must be an absolute path",
			}
		}
		return filepath.Clean(raw), nil
	}
	if raw := strings.TrimSpace(environment["LINGER_HOME"]); raw != "" {
		if !filepath.IsAbs(raw) {
			return "", &Warning{
				File:   LingerHomeEnv,
				Code:   WarnDirInvalid,
				Reason: "LINGER_HOME must be an absolute path",
			}
		}
		return filepath.Join(filepath.Clean(raw), "harnesses"), nil
	}
	home := strings.TrimSpace(environment["HOME"])
	if home == "" {
		home = strings.TrimSpace(environment["USERPROFILE"])
	}
	if home == "" || !filepath.IsAbs(home) {
		return "", nil
	}
	return filepath.Join(filepath.Clean(home), ".linger", "harnesses"), nil
}

// LoadFromEnvironment resolves the Computer-local harness directory from
// environment and loads all valid *.json descriptors from it. Malformed or
// invalid files produce structured warnings and are skipped without error.
func LoadFromEnvironment(environment map[string]string) LoadResult {
	return LoadFromEnvironmentWithLogger(environment, slog.Default())
}

// LoadFromEnvironmentWithLogger is LoadFromEnvironment with an explicit logger
// for structured warning diagnostics (nil disables logging while still
// returning LoadResult.Warnings).
func LoadFromEnvironmentWithLogger(environment map[string]string, logger *slog.Logger) LoadResult {
	dir, warn := ResolveDir(environment)
	if warn != nil {
		if logger != nil {
			logger.Warn("runner.harness_descriptor.skipped", "file", warn.File, "code", warn.Code, "reason", warn.Reason)
		}
		return LoadResult{Warnings: []Warning{*warn}}
	}
	if dir == "" {
		return LoadResult{}
	}
	return LoadDirWithLogger(dir, logger)
}

// LoadDir loads all valid *.json descriptors directly inside dir. Missing
// directories yield an empty LoadResult with no warnings; invalid files emit
// structured warnings and are skipped cleanly.
func LoadDir(dir string) LoadResult {
	return LoadDirWithLogger(dir, slog.Default())
}

// LoadDirWithLogger is LoadDir with an explicit logger for structured warning
// diagnostics (nil disables logging while still returning LoadResult.Warnings).
func LoadDirWithLogger(dir string, logger *slog.Logger) LoadResult {
	result := LoadResult{Directory: dir}
	recordWarning := func(file, code, reason string) {
		warning := Warning{File: file, Code: code, Reason: reason}
		result.Warnings = append(result.Warnings, warning)
		if logger != nil {
			logger.Warn("runner.harness_descriptor.skipped", "file", file, "code", code, "reason", reason)
		}
	}
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return result
	}
	if !filepath.IsAbs(trimmed) {
		recordWarning(filepath.Base(trimmed), WarnDirInvalid, "harness directory must be an absolute path")
		return result
	}
	cleanDir := filepath.Clean(trimmed)
	result.Directory = cleanDir
	dirInfo, err := os.Stat(cleanDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result
		}
		recordWarning(filepath.Base(cleanDir), WarnDirUnreadable, fmt.Sprintf("unable to stat harness directory: %v", err))
		return result
	}
	if !dirInfo.IsDir() {
		recordWarning(filepath.Base(cleanDir), WarnDirUnreadable, "harness directory path is not a directory")
		return result
	}
	if runtime.GOOS != "windows" && dirInfo.Mode().Perm()&0o002 != 0 {
		recordWarning(filepath.Base(cleanDir), WarnDirInvalid, "harness directory must not be world-writable")
		return result
	}
	entries, err := os.ReadDir(cleanDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result
		}
		recordWarning(filepath.Base(cleanDir), WarnDirUnreadable, fmt.Sprintf("unable to read harness directory: %v", err))
		return result
	}

	seenIDs := make(map[string]string)
	seenEnvVars := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		fullPath := filepath.Join(cleanDir, name)
		data, warnCode, warnReason := readDescriptorFile(fullPath)
		if warnCode != "" {
			recordWarning(name, warnCode, warnReason)
			continue
		}
		desc, err := Parse(data)
		if err != nil {
			code := WarnJSONInvalid
			var validationErr *ValidationError
			if errors.As(err, &validationErr) && validationErr.Code != "" {
				code = validationErr.Code
			}
			recordWarning(name, code, err.Error())
			continue
		}
		if previous, dup := seenIDs[desc.ID]; dup {
			recordWarning(name, WarnIDDuplicate, fmt.Sprintf("duplicate harness id %q (already loaded from %s)", desc.ID, previous))
			continue
		}
		if envVar, ok := PathEnvVar(desc.ID); ok {
			if previous, dup := seenEnvVars[envVar]; dup {
				recordWarning(name, WarnIDDuplicate, fmt.Sprintf("harness id %q collides on %s with %s", desc.ID, envVar, previous))
				continue
			}
			seenEnvVars[envVar] = name
		}
		seenIDs[desc.ID] = name
		desc.SourcePath = fullPath
		result.Descriptors = append(result.Descriptors, desc)
	}
	return result
}

func readDescriptorFile(path string) (data []byte, warnCode, warnReason string) {
	lstatInfo, err := os.Lstat(path)
	if err != nil {
		return nil, WarnFileUnreadable, fmt.Sprintf("unable to stat descriptor file: %v", err)
	}
	if !lstatInfo.Mode().IsRegular() {
		return nil, WarnFileUnsafe, "descriptor path must be a regular non-symlink file"
	}
	file, unsafe, err := openRegularDescriptorFile(path)
	if err != nil {
		if unsafe {
			return nil, WarnFileUnsafe, fmt.Sprintf("descriptor file is unsafe: %v", err)
		}
		return nil, WarnFileUnreadable, fmt.Sprintf("unable to open descriptor file: %v", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, WarnFileUnreadable, fmt.Sprintf("unable to stat descriptor file: %v", err)
	}
	if !info.Mode().IsRegular() || !os.SameFile(lstatInfo, info) {
		return nil, WarnFileUnsafe, "descriptor path must be a regular non-symlink file"
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o002 != 0 {
		return nil, WarnFileUnsafe, "descriptor file must not be world-writable"
	}
	data, err = io.ReadAll(io.LimitReader(file, MaxDescriptorBytes+1))
	if err != nil {
		return nil, WarnFileUnreadable, fmt.Sprintf("unable to read descriptor file: %v", err)
	}
	if len(data) > MaxDescriptorBytes {
		return nil, WarnFileTooLarge, fmt.Sprintf("descriptor file exceeds maximum size of %d bytes", MaxDescriptorBytes)
	}
	return data, "", ""
}
