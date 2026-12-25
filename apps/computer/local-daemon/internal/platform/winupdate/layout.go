package winupdate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

const (
	// CurrentPointerFileName is the atomic pointer file at the root of
	// installDir identifying the active app-<version> subdirectory.
	CurrentPointerFileName = "current.json"
	// ApplyResultFileName persists structured failure details from
	// apply-windows-update so Desktop can inform the user and offer a 0-byte
	// retry on next launch.
	ApplyResultFileName = "update-apply-result.json"
	// AppDirPrefix prefixes every versioned payload directory inside installDir.
	AppDirPrefix = "app-"
	// LegacyExePrefix prefixes displaced legacy flat Linger.exe files swept on
	// subsequent idle startup GC.
	LegacyExePrefix = ".Linger-legacy-exe-"

	CurrentPointerSchema = 1
	ApplyResultSchema    = 1

	// LegacyInstallerStubContent is the 1-line marker left at
	// resources/app/dist/installer/installer.js for pre-versioned uninstallers
	// after legacy flat resources/app payloads are swept.
	LegacyInstallerStubContent = "// Forwarded by Linger thin launcher to the active app-<version> installer.\n"

	maxPointerBytes = 64 << 10
)

var (
	// LauncherRelParts is the relative path of the thin launcher copy bundled
	// inside every versioned Windows payload.
	LauncherRelParts = []string{"resources", "launcher", "Linger.exe"}
	// LegacyInstallerScriptRelParts is the installer.js path that pre-versioned
	// NSIS uninstallers probe before invoking Linger.exe --stop.
	LegacyInstallerScriptRelParts = []string{"resources", "app", "dist", "installer", "installer.js"}

	appDirNamePattern    = regexp.MustCompile(`^app-[0-9A-Za-z][0-9A-Za-z._-]*$`)
	appDirSemverPattern  = regexp.MustCompile(`^app-(\d+\.\d+\.\d+(?:-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?)$`)
	appDirSuffixedSemver = regexp.MustCompile(`^app-(\d+\.\d+\.\d+(?:-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?)-(\d{10,})(?:-\d+)?$`)
)

// CurrentPointer identifies the active versioned directory inside installDir.
type CurrentPointer struct {
	Schema  int    `json:"schema"`
	Version string `json:"version"`
	Dir     string `json:"dir"`
}

// ApplyResult captures a structured failure receipt from apply-windows-update
// written outside installDir so the restarted previous app can surface a
// friendly localized error and keep the verified staged package for retry.
type ApplyResult struct {
	Schema           int              `json:"schema"`
	Version          string           `json:"version"`
	Stage            string           `json:"stage"`
	ErrorCode        string           `json:"errorCode"`
	Error            string           `json:"error"`
	LockingProcesses []LockingProcess `json:"lockingProcesses,omitempty"`
	OccurredAt       string           `json:"occurredAt"`
	LogPath          string           `json:"logPath,omitempty"`
	StagedDir        string           `json:"stagedDir,omitempty"`
	ArchivePath      string           `json:"archivePath,omitempty"`
	StagedSHA256     string           `json:"stagedSha256,omitempty"`
	StagedTreeSHA256 string           `json:"stagedTreeSha256,omitempty"`
	RollbackFailed   bool             `json:"rollbackFailed,omitempty"`
	RollbackError    string           `json:"rollbackError,omitempty"`
}

// IsValidAppDirName reports whether name is a single safe app-<version>
// directory segment without traversal or path separators.
func IsValidAppDirName(name string) bool {
	if !appDirNamePattern.MatchString(name) {
		return false
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return false
	}
	return true
}

// ExtractVersionFromAppDir returns the semantic version encoded in an app-*
// directory name, handling collision-disambiguated suffixes such as
// app-0.2.9-1700000000000.
func ExtractVersionFromAppDir(name string) (string, bool) {
	if !IsValidAppDirName(name) {
		return "", false
	}
	if m := appDirSuffixedSemver.FindStringSubmatch(name); len(m) == 3 {
		return m[1], true
	}
	if m := appDirSemverPattern.FindStringSubmatch(name); len(m) == 2 {
		return m[1], true
	}
	return "", false
}

// ParseCurrentPointer validates a current.json payload.
func ParseCurrentPointer(data []byte) (CurrentPointer, error) {
	if len(data) == 0 || len(data) > maxPointerBytes {
		return CurrentPointer{}, errors.New("current pointer size out of bounds")
	}
	var ptr CurrentPointer
	if err := json.Unmarshal(data, &ptr); err != nil {
		return CurrentPointer{}, fmt.Errorf("parse current pointer: %w", err)
	}
	if ptr.Schema != CurrentPointerSchema {
		return CurrentPointer{}, fmt.Errorf("unsupported current pointer schema %d", ptr.Schema)
	}
	if !IsValidAppDirName(ptr.Dir) {
		return CurrentPointer{}, fmt.Errorf("invalid current pointer dir %q", ptr.Dir)
	}
	if strings.TrimSpace(ptr.Version) == "" {
		return CurrentPointer{}, errors.New("current pointer missing version")
	}
	return ptr, nil
}

// MarshalCurrentPointer serializes a validated current.json payload.
func MarshalCurrentPointer(version, dirName string) ([]byte, error) {
	if !IsValidAppDirName(dirName) {
		return nil, fmt.Errorf("invalid app dir name %q", dirName)
	}
	if strings.TrimSpace(version) == "" {
		return nil, errors.New("version is required")
	}
	data, err := json.Marshal(CurrentPointer{
		Schema:  CurrentPointerSchema,
		Version: version,
		Dir:     dirName,
	})
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// MarshalApplyResult serializes a structured update-apply-result.json receipt.
func MarshalApplyResult(res ApplyResult) ([]byte, error) {
	res.Schema = ApplyResultSchema
	data, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

type parsedSemver struct {
	major int
	minor int
	patch int
	pre   []string
}

func parseSemver(raw string) (parsedSemver, bool) {
	trimmed := strings.TrimSpace(raw)
	if idx := strings.IndexByte(trimmed, '+'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	core := trimmed
	var pre []string
	if idx := strings.IndexByte(trimmed, '-'); idx >= 0 {
		core = trimmed[:idx]
		prePart := trimmed[idx+1:]
		if prePart == "" {
			return parsedSemver{}, false
		}
		pre = strings.Split(prePart, ".")
		for _, p := range pre {
			if p == "" {
				return parsedSemver{}, false
			}
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return parsedSemver{}, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	patch, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || major < 0 || minor < 0 || patch < 0 {
		return parsedSemver{}, false
	}
	return parsedSemver{major: major, minor: minor, patch: patch, pre: pre}, true
}

// CompareSemver compares two semantic versions according to SemVer 2.0.0 rules
// (returning -1, 0, or 1).
func CompareSemver(a, b string) int {
	pa, oka := parseSemver(a)
	pb, okb := parseSemver(b)
	if !oka && !okb {
		return strings.Compare(a, b)
	}
	if !oka {
		return -1
	}
	if !okb {
		return 1
	}
	if pa.major != pb.major {
		return compareInt(pa.major, pb.major)
	}
	if pa.minor != pb.minor {
		return compareInt(pa.minor, pb.minor)
	}
	if pa.patch != pb.patch {
		return compareInt(pa.patch, pb.patch)
	}
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0
	}
	if len(pa.pre) == 0 {
		return 1
	}
	if len(pb.pre) == 0 {
		return -1
	}
	n := len(pa.pre)
	if len(pb.pre) < n {
		n = len(pb.pre)
	}
	for i := 0; i < n; i++ {
		if pa.pre[i] == pb.pre[i] {
			continue
		}
		na, erra := strconv.Atoi(pa.pre[i])
		nb, errb := strconv.Atoi(pb.pre[i])
		switch {
		case erra == nil && errb == nil:
			return compareInt(na, nb)
		case erra == nil:
			return -1
		case errb == nil:
			return 1
		default:
			return strings.Compare(pa.pre[i], pb.pre[i])
		}
	}
	return compareInt(len(pa.pre), len(pb.pre))
}

func compareInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// ResolveActiveVersionDir resolves the active versioned payload directory under
// installDir by reading current.json first and falling back to the highest
// valid semver app-* directory containing a valid Linger.exe.
//
// validateTarget is called with (versionDir, exePath) and must return true
// only when both are safe, non-reparse paths and exePath is a regular file.
func ResolveActiveVersionDir(
	installDir string,
	readPointer func(path string) ([]byte, error),
	validateTarget func(versionDir, exePath string) bool,
) (versionDir string, version string, err error) {
	if readPointer == nil {
		readPointer = os.ReadFile
	}
	pointerPath := filepath.Join(installDir, CurrentPointerFileName)
	if data, readErr := readPointer(pointerPath); readErr == nil {
		if ptr, parseErr := ParseCurrentPointer(data); parseErr == nil {
			candidateDir := filepath.Join(installDir, ptr.Dir)
			candidateExe := filepath.Join(candidateDir, "Linger.exe")
			if validateTarget(candidateDir, candidateExe) {
				return candidateDir, ptr.Version, nil
			}
		}
	}

	entries, readDirErr := os.ReadDir(installDir)
	if readDirErr != nil {
		return "", "", fmt.Errorf("scan install directory %s: %w", installDir, readDirErr)
	}
	type candidate struct {
		dirName string
		dirPath string
		version string
	}
	var candidates []candidate
	for _, entry := range entries {
		name := entry.Name()
		ver, ok := ExtractVersionFromAppDir(name)
		if !ok {
			continue
		}
		dirPath := filepath.Join(installDir, name)
		exePath := filepath.Join(dirPath, "Linger.exe")
		if !validateTarget(dirPath, exePath) {
			continue
		}
		candidates = append(candidates, candidate{
			dirName: name,
			dirPath: dirPath,
			version: ver,
		})
	}
	if len(candidates) == 0 {
		return "", "", fmt.Errorf("no valid app-* installation found in %s", installDir)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if cmp := CompareSemver(candidates[i].version, candidates[j].version); cmp != 0 {
			return cmp > 0
		}
		return candidates[i].dirName > candidates[j].dirName
	})
	best := candidates[0]
	return best.dirPath, best.version, nil
}

// ChooseTargetAppDir selects a fresh app-<version> directory name under
// installDir. If app-<version> matches any path in protectedDirs (such as the
// currently active version directory) or already exists and cannot be removed,
// it falls back to a timestamped suffix that still satisfies IsValidAppDirName.
func ChooseTargetAppDir(installDir, version string, now time.Time, protectedDirs ...string) (dirName string, fullPath string, err error) {
	preferred := AppDirPrefix + version
	if !IsValidAppDirName(preferred) {
		return "", "", fmt.Errorf("invalid target app dir name %q", preferred)
	}
	candidate := filepath.Join(installDir, preferred)
	isProtected := false
	for _, protected := range protectedDirs {
		if protected != "" && strings.EqualFold(filepath.Clean(candidate), filepath.Clean(protected)) {
			isProtected = true
			break
		}
	}
	if !isProtected {
		if _, statErr := os.Lstat(candidate); errors.Is(statErr, os.ErrNotExist) {
			return preferred, candidate, nil
		}
		if removeErr := os.RemoveAll(candidate); removeErr == nil {
			if _, statErr := os.Lstat(candidate); errors.Is(statErr, os.ErrNotExist) {
				return preferred, candidate, nil
			}
		}
	}
	ts := now.UnixMilli()
	base := fmt.Sprintf("%s-%d", preferred, ts)
	candidate = filepath.Join(installDir, base)
	if _, statErr := os.Lstat(candidate); errors.Is(statErr, os.ErrNotExist) {
		return base, candidate, nil
	}
	for i := 1; i <= 100; i++ {
		name := fmt.Sprintf("%s-%d", base, i)
		candidate = filepath.Join(installDir, name)
		if _, statErr := os.Lstat(candidate); errors.Is(statErr, os.ErrNotExist) {
			return name, candidate, nil
		}
	}
	return "", "", errors.New("could not allocate unique app version directory")
}

// FileSHA256Hex computes the lowercase hex SHA-256 digest of filePath.
func FileSHA256Hex(filePath string) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

const (
	stagedTreeHashMinWorkers  = 4
	stagedTreeHashMaxWorkers  = 16
	stagedTreeHashBufferBytes = 256 << 10
)

func hashFileSHA256ExactWithBuf(
	filePath string,
	expectedSize int64,
	entryRel string,
	buf []byte,
	openFile func(string) (*os.File, error),
) (string, error) {
	if openFile == nil {
		openFile = os.Open
	}
	file, err := openFile(filePath)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("staged update contains unsupported entry: %s", entryRel)
	}
	if info.Size() != expectedSize {
		return "", fmt.Errorf("staged update file changed while hashing: %s", entryRel)
	}
	hasher := sha256.New()
	written, err := io.CopyBuffer(hasher, io.LimitReader(file, expectedSize+1), buf)
	if err != nil {
		return "", err
	}
	if written != expectedSize {
		return "", fmt.Errorf("staged update file changed while hashing: %s", entryRel)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func defaultStagedTreeHashWorkers() int {
	workers := runtime.GOMAXPROCS(0) * 2
	if workers < stagedTreeHashMinWorkers {
		return stagedTreeHashMinWorkers
	}
	if workers > stagedTreeHashMaxWorkers {
		return stagedTreeHashMaxWorkers
	}
	return workers
}

func compareUTF16CodeUnits(a, b string) int {
	ua := utf16.Encode([]rune(a))
	ub := utf16.Encode([]rune(b))
	n := len(ua)
	if len(ub) < n {
		n = len(ub)
	}
	for i := 0; i < n; i++ {
		if ua[i] < ub[i] {
			return -1
		}
		if ua[i] > ub[i] {
			return 1
		}
	}
	return compareInt(len(ua), len(ub))
}

func marshalJSONStringNoEscapeHTML(s string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

type stagedTreeEntry struct {
	isDir      bool
	encodedRel string
	entryRel   string
	fullPath   string
	size       int64
	fileSlot   int
}

// ComputeStagedTreeSHA256 computes a deterministic SHA-256 digest covering the
// entire directory tree and file contents of rootDir using the exact same
// canonical wire format as Desktop's computeWindowsStagedTreeSha256, with
// bounded parallel file hashing across worker goroutines.
//
// checkDir validates each directory during traversal (e.g. rejecting Windows
// reparse points), and openFile opens each regular file for hashing (defaulting
// to os.Open; Windows passes openRegularFileForReadNoReparse so reparse checks
// and hashing share a single handle with no TOCTOU gap). Fails closed on
// symlinks, non-regular files, and size mutations during hashing.
func ComputeStagedTreeSHA256(
	rootDir string,
	checkDir func(dirPath string) error,
	openFile func(filePath string) (*os.File, error),
) (string, error) {
	return computeStagedTreeSHA256Workers(rootDir, checkDir, openFile, defaultStagedTreeHashWorkers())
}

func computeStagedTreeSHA256Workers(
	rootDir string,
	checkDir func(dirPath string) error,
	openFile func(filePath string) (*os.File, error),
	workers int,
) (string, error) {
	if workers < 1 {
		workers = 1
	}
	rootInfo, err := os.Lstat(rootDir)
	if err != nil {
		return "", err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return "", fmt.Errorf("staged update root is not a real directory: %s", rootDir)
	}
	if checkDir != nil {
		if err := checkDir(rootDir); err != nil {
			return "", err
		}
	}

	var ordered []stagedTreeEntry
	var files []stagedTreeEntry
	var walk func(dir, relPrefix string) error
	walk = func(dir, relPrefix string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		sort.Slice(names, func(i, j int) bool {
			return compareUTF16CodeUnits(names[i], names[j]) < 0
		})
		for _, name := range names {
			fullPath := filepath.Join(dir, name)
			entryRel := name
			if relPrefix != "" {
				entryRel = relPrefix + "/" + name
			}
			info, err := os.Lstat(fullPath)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("staged update contains symbolic link: %s", entryRel)
			}
			encodedRel, err := marshalJSONStringNoEscapeHTML(entryRel)
			if err != nil {
				return err
			}
			if info.IsDir() {
				if checkDir != nil {
					if err := checkDir(fullPath); err != nil {
						return err
					}
				}
				ordered = append(ordered, stagedTreeEntry{
					isDir:      true,
					encodedRel: encodedRel,
					entryRel:   entryRel,
					fullPath:   fullPath,
					fileSlot:   -1,
				})
				if err := walk(fullPath, entryRel); err != nil {
					return err
				}
				continue
			}
			if info.Mode().IsRegular() {
				slot := len(files)
				entry := stagedTreeEntry{
					isDir:      false,
					encodedRel: encodedRel,
					entryRel:   entryRel,
					fullPath:   fullPath,
					size:       info.Size(),
					fileSlot:   slot,
				}
				ordered = append(ordered, entry)
				files = append(files, entry)
				continue
			}
			return fmt.Errorf("staged update contains unsupported entry: %s", entryRel)
		}
		return nil
	}
	if err := walk(rootDir, ""); err != nil {
		return "", err
	}

	fileHashes := make([]string, len(files))
	if len(files) > 0 {
		workerCount := workers
		if workerCount > len(files) {
			workerCount = len(files)
		}
		var nextIdx atomic.Int64
		var failed atomic.Bool
		var firstErr error
		var errOnce sync.Once
		var wg sync.WaitGroup
		wg.Add(workerCount)
		for range workerCount {
			go func() {
				defer wg.Done()
				buf := make([]byte, stagedTreeHashBufferBytes)
				for !failed.Load() {
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(files) {
						return
					}
					entry := files[idx]
					digest, hashErr := hashFileSHA256ExactWithBuf(entry.fullPath, entry.size, entry.entryRel, buf, openFile)
					if hashErr != nil {
						errOnce.Do(func() { firstErr = hashErr })
						failed.Store(true)
						return
					}
					fileHashes[idx] = digest
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return "", firstErr
		}
	}

	treeHash := sha256.New()
	for _, entry := range ordered {
		if entry.isDir {
			fmt.Fprintf(treeHash, "D\t%s\n", entry.encodedRel)
		} else {
			fmt.Fprintf(treeHash, "F\t%s\t%d\t%s\n", entry.encodedRel, entry.size, fileHashes[entry.fileSlot])
		}
	}
	return hex.EncodeToString(treeHash.Sum(nil)), nil
}

// IsLegacyFlatRootCleanupCandidate reports whether a root entry in installDir
// belongs to a pre-versioned (<= 0.2.8) flat Electron installation and is safe
// to sweep best-effort once outer Linger.exe is confirmed to be the thin
// launcher. It intentionally excludes Linger.exe, Uninstall Linger.exe,
// current.json, app-*, and resources/.
func IsLegacyFlatRootCleanupCandidate(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, strings.ToLower(LegacyExePrefix)) {
		return true
	}
	switch lower {
	case "locales",
		"swiftshader",
		"chrome_100_percent.pak",
		"chrome_200_percent.pak",
		"d3dcompiler_47.dll",
		"ffmpeg.dll",
		"icudtl.dat",
		"libegl.dll",
		"libglesv2.dll",
		"license",
		"licenses.chromium.html",
		"resources.pak",
		"snapshot_blob.bin",
		"v8_context_snapshot.bin",
		"version",
		"vk_swiftshader.dll",
		"vk_swiftshader_icd.json",
		"vulkan-1.dll":
		return true
	}
	return strings.HasSuffix(lower, ".dll") ||
		strings.HasSuffix(lower, ".pak") ||
		strings.HasSuffix(lower, ".bin") ||
		strings.HasSuffix(lower, ".dat")
}

// LegacyFlatResourceSubdirs lists subdirectories and files inside legacy flat
// resources/ that may be swept best-effort while preserving
// resources/stops-services and resources/app/dist/installer/installer.js for
// legacy uninstallers.
var LegacyFlatResourceSubdirs = []string{
	"cli",
	"computer",
	"runtime",
	"launcher",
	"linger.ico",
}

// SweepLegacyResourcesApp removes legacy flat payload files under
// <installDir>/resources/app (such as dist/installer/native archives and
// bundled-localmodels-*.tgz) while preserving the single 1-line compatibility
// stub at resources/app/dist/installer/installer.js.
//
// Aborts completely without deleting or writing anything if any segment along
// installDir -> resources -> app -> dist -> installer -> installer.js is a
// symlink, junction, or reparse point redirecting outside installDir.
func SweepLegacyResourcesApp(
	installDir string,
	verifyDir func(string) error,
	onErr func(relPath string, err error),
) {
	// Verify installDir itself is a real non-symlink/non-reparse directory bound
	// to its parent's canonical path before inspecting or touching any child.
	absInstall, err := filepath.Abs(installDir)
	if err != nil {
		return
	}
	cleanInstall := filepath.Clean(absInstall)
	parentInstall := filepath.Dir(cleanInstall)
	if parentInstall == cleanInstall {
		return
	}
	rootInfo, statErr := os.Lstat(cleanInstall)
	if statErr != nil || !rootInfo.IsDir() || rootInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return
	}
	if verifyDir != nil {
		if err := verifyDir(cleanInstall); err != nil {
			return
		}
	}
	realParent, err := filepath.EvalSymlinks(parentInstall)
	if err != nil {
		return
	}
	realInstallDir, err := filepath.EvalSymlinks(cleanInstall)
	if err != nil {
		return
	}
	expectedRootReal := filepath.Join(realParent, filepath.Base(cleanInstall))
	if !strings.EqualFold(filepath.Clean(realInstallDir), filepath.Clean(expectedRootReal)) {
		return
	}
	checkDir := func(dir, expectedReal string) (exists bool, ok bool) {
		info, statErr := os.Lstat(dir)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return false, true
			}
			return false, false
		}
		if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return true, false
		}
		if verifyDir != nil {
			if err := verifyDir(dir); err != nil {
				return true, false
			}
		}
		resolved, evalErr := filepath.EvalSymlinks(dir)
		if evalErr != nil || !strings.EqualFold(filepath.Clean(resolved), filepath.Clean(expectedReal)) {
			return true, false
		}
		return true, true
	}
	isSafeFileOrMissing := func(filePath, expectedParentReal string) bool {
		info, statErr := os.Lstat(filePath)
		if statErr != nil {
			return errors.Is(statErr, os.ErrNotExist)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		resolved, evalErr := filepath.EvalSymlinks(filePath)
		if evalErr != nil {
			return false
		}
		return strings.EqualFold(filepath.Clean(filepath.Dir(resolved)), filepath.Clean(expectedParentReal))
	}

	dirSegments := LegacyInstallerScriptRelParts[:len(LegacyInstallerScriptRelParts)-1]
	stubName := LegacyInstallerScriptRelParts[len(LegacyInstallerScriptRelParts)-1]

	// Phase 1: preflight-verify every existing segment from installDir -> dirname(stubPath).
	cur := installDir
	expectedReal := realInstallDir
	for i, seg := range dirSegments {
		cur = filepath.Join(cur, seg)
		expectedReal = filepath.Join(expectedReal, seg)
		exists, ok := checkDir(cur, expectedReal)
		if !ok {
			return
		}
		if !exists {
			if i < 2 {
				// No legacy resources or resources/app directory exists.
				return
			}
			break
		}
	}

	stubParent := filepath.Join(append([]string{installDir}, dirSegments...)...)
	expectedStubParentReal := filepath.Join(append([]string{realInstallDir}, dirSegments...)...)
	stubPath := filepath.Join(stubParent, stubName)
	parentExists, parentOK := checkDir(stubParent, expectedStubParentReal)
	if !parentOK {
		return
	}
	if parentExists && !isSafeFileOrMissing(stubPath, expectedStubParentReal) {
		return
	}

	// Phase 2: sweep non-stub children along resources/app -> dist -> installer.
	keepChain := LegacyInstallerScriptRelParts[2:] // dist, installer, installer.js
	cursor := filepath.Join(installDir, "resources", "app")
	expectedCursorReal := filepath.Join(realInstallDir, "resources", "app")
	for _, keepSegment := range keepChain {
		exists, ok := checkDir(cursor, expectedCursorReal)
		if !ok {
			return
		}
		if !exists {
			break
		}
		entries, readErr := os.ReadDir(cursor)
		if readErr != nil {
			break
		}
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), keepSegment) {
				continue
			}
			target := filepath.Join(cursor, entry.Name())
			if rmErr := os.RemoveAll(target); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && onErr != nil {
				rel, _ := filepath.Rel(installDir, target)
				onErr(rel, rmErr)
			}
		}
		cursor = filepath.Join(cursor, keepSegment)
		expectedCursorReal = filepath.Join(expectedCursorReal, keepSegment)
	}

	// Phase 3: create missing parent segments one level at a time, re-verifying
	// each step before writing the 1-line compat stub.
	cur = installDir
	expectedReal = realInstallDir
	for _, seg := range dirSegments {
		cur = filepath.Join(cur, seg)
		expectedReal = filepath.Join(expectedReal, seg)
		exists, ok := checkDir(cur, expectedReal)
		if !ok {
			return
		}
		if !exists {
			if mkErr := os.Mkdir(cur, 0o750); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				if onErr != nil {
					rel, _ := filepath.Rel(installDir, cur)
					onErr(rel, mkErr)
				}
				return
			}
			exists, ok = checkDir(cur, expectedReal)
			if !exists || !ok {
				return
			}
		}
	}

	if !isSafeFileOrMissing(stubPath, expectedStubParentReal) {
		return
	}
	if existing, readErr := os.ReadFile(stubPath); readErr == nil && string(existing) == LegacyInstallerStubContent {
		return
	}
	if exists, ok := checkDir(stubParent, expectedStubParentReal); !exists || !ok {
		return
	}
	if !isSafeFileOrMissing(stubPath, expectedStubParentReal) {
		return
	}
	if writeErr := os.WriteFile(stubPath, []byte(LegacyInstallerStubContent), 0o600); writeErr != nil && onErr != nil {
		onErr(filepath.Join(LegacyInstallerScriptRelParts...), writeErr)
	}
}
