package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

type treeScope uint8

const (
	skillContents treeScope = iota
	packageContents
	packageSurface
	installationContents
)

// runtimeFolder holds the npm programs Linger installs into a package.
const (
	runtimeFolder = "runtime"
	dependencies  = runtimeFolder + "/node_modules"
)
const dependencyCheckInterval = 15 * time.Minute

// Desktop records the source and digest of a marketplace package in this file.
const (
	receiptFile     = ".linger-source"
	maxReceiptBytes = 128 * 1024
)

// officialMarketplace equals defaultMarketplace in @linger/service-kit.
const officialMarketplace = "simplexai-labs/linger-plugins"

// officialPackage reports whether Desktop installed these exact contents from
// Linger's own marketplace. A local edit makes the package unverified again.
func officialPackage(root string) bool {
	data, err := privatefs.ReadFile(filepath.Join(root, receiptFile), maxReceiptBytes)
	if err != nil {
		return false
	}
	var receipt struct {
		Repo          string `json:"repo"`
		ContentDigest string `json:"contentDigest"`
	}
	if json.Unmarshal(data, &receipt) != nil || receipt.Repo != officialMarketplace {
		return false
	}
	digest, err := hashTree(root, installationContents)
	return err == nil && digest == receipt.ContentDigest
}

// mayRunLocally applies the Computer-wide switch for unverified plugins.
func (spec Spec) mayRunLocally(allowUnverified bool) bool {
	return spec.official || allowUnverified
}

// The full fingerprint is the only grant identity. Only a monitor sweep may
// reuse a recent verification, and only while the package surface still matches.
func (spec *Spec) verifyPackage(previous Spec) error {
	root := spec.sourcePath
	if info, err := os.Lstat(filepath.Join(root, dependencies)); err == nil && info.IsDir() {
		digest, err := spec.hashTree(packageSurface)
		if err != nil {
			return err
		}
		spec.surfaceDigest = digest
		if previous.sourcePath == root && previous.surfaceDigest == digest && time.Since(previous.verifiedAt) < dependencyCheckInterval {
			spec.fingerprint, spec.verifiedAt = previous.fingerprint, previous.verifiedAt
			return nil
		}
	}
	digest, err := spec.hashTree(packageContents)
	if err != nil {
		return err
	}
	spec.fingerprint, spec.verifiedAt = digest, time.Now()
	return nil
}

func dependencyCachePath(rel string) bool {
	return strings.HasPrefix(rel, dependencies+"/") && !strings.HasPrefix(rel, dependencies+"/.bin/") && strings.Contains(rel+"/", "/.cache/")
}

func hashTree(srcRoot string, scope treeScope) (string, error) {
	return (&Spec{sourcePath: srcRoot}).hashTree(scope)
}

func packageTarget(root, path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(rel) || dependencyCachePath(filepath.ToSlash(rel)) {
		return "", fs.ErrInvalid
	}
	return resolved, nil
}

// Feed package and Skill digests from the same stream. A second read could
// approve Skill bytes that were never part of the owner's package fingerprint.
func (spec *Spec) hashTree(scope treeScope) (string, error) {
	srcRoot, skills := spec.sourcePath, spec.Skills
	spec.hasBin = false
	byName := make(map[string]hash.Hash, len(skills))
	for _, s := range skills {
		byName[s.Name] = sha256.New()
	}
	h := sha256.New()
	root, err := filepath.EvalSymlinks(srcRoot)
	if err != nil {
		return "", err
	}
	err = filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(srcRoot, path)
		if rel == "." && !d.IsDir() {
			return fs.ErrInvalid
		}
		if relErr != nil || rel == "." {
			return relErr
		}
		slashRel := filepath.ToSlash(rel)
		// The receipt contains this digest, and Linger adds the installed
		// programs later. Owner consent still covers both.
		if scope == installationContents && slashRel == receiptFile {
			if !d.Type().IsRegular() {
				return fs.ErrInvalid
			}
			return nil
		}
		if scope == installationContents && slashRel == runtimeFolder && d.IsDir() {
			return fs.SkipDir
		}
		if top, _, _ := strings.Cut(slashRel, "/"); !d.IsDir() && strings.EqualFold(top, "bin") {
			spec.hasBin = true
		}
		if scope != skillContents && strings.HasPrefix(slashRel, dependencies+"/") {
			if scope == packageSurface && d.IsDir() && slashRel != dependencies+"/.bin" {
				return fs.SkipDir
			}
		}
		var skill hash.Hash
		var subpath string
		if len(byName) > 0 && strings.HasPrefix(slashRel, "skills/") {
			if name, rel, found := strings.Cut(slashRel[len("skills/"):], "/"); found {
				skill, subpath = byName[name], rel
			}
		}
		if d.Type()&os.ModeSymlink != 0 {
			if skill != nil {
				return fs.ErrInvalid
			}
			// npm links are safe only when their target is also covered by this tree.
			if _, err := packageTarget(root, path); err != nil {
				return err
			}
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(h, "L:%s\x00%s\x00", slashRel, target)
			return nil
		}
		if d.IsDir() {
			if skill != nil {
				_, _ = fmt.Fprintf(skill, "D:%s\x00", subpath)
			}
			_, _ = fmt.Fprintf(h, "D:%s\x00", slashRel)
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return fs.ErrInvalid
		}
		file, readErr := os.Open(path)
		if readErr != nil {
			return readErr
		}
		defer file.Close()
		execBit := 0
		if info.Mode().Perm()&0o111 != 0 {
			execBit = 1
		}
		_, _ = fmt.Fprintf(h, "F:%s:%d:%d\x00", slashRel, execBit, info.Size())
		var out io.Writer = h
		if skill != nil {
			_, _ = fmt.Fprintf(skill, "F:%s:%d:%d\x00", subpath, execBit, info.Size())
			out = io.MultiWriter(h, skill)
		}
		if _, err := io.Copy(out, file); err != nil {
			return err
		}
		_, _ = out.Write([]byte{0})
		return nil
	})
	if err != nil {
		return "", err
	}
	for i := range skills {
		skills[i].digest = hex.EncodeToString(byName[skills[i].Name].Sum(nil))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// canLaunch checks the reviewed bytes on process creation, outside the
// publication lock. A policy change during verification invalidates the result.
func (m *Manager) canLaunch(id string, grant uint64) bool {
	m.cacheMu.Lock()
	item := m.active[id]
	m.cacheMu.Unlock()
	if grant == 0 || item.localGrant != grant || !item.spec.matchesFingerprint() {
		return false
	}
	return m.grantActive(id, grant)
}

func (m *Manager) grantActive(id string, grant uint64) bool {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	return grant != 0 && m.active[id].localGrant == grant
}

func (spec Spec) matchesFingerprint() bool {
	if spec.verifiedAt.IsZero() {
		data, err := privatefs.ReadFile(spec.sourcePath, maxManifestBytes)
		return err == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == spec.fingerprint
	}
	digest, err := hashTree(spec.sourcePath, packageContents)
	return err == nil && digest == spec.fingerprint
}
