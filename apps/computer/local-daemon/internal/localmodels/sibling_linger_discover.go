package localmodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

var (
	siblingShardRe       = regexp.MustCompile(`(?i)-(\d{5})-of-(\d{5})\.gguf$`)
	siblingQuantRe       = regexp.MustCompile(`(?i)(IQ[1-4]_(?:XS|XXS|S|M|NL)|Q[2-8]_[01K](?:_[SMLX]+)?|BF16|F16|F32|FP16|FP32|MXFP4)`)
	cleanTrailingShardRe = regexp.MustCompile(`(?i)[-_ ]?\d{5}[-_ ]of[-_ ]\d{5}$`)
	cleanTechTokenRe     = regexp.MustCompile(`(?i)^(?:iq\d+_[a-z0-9_]+|q\d+_[0-9k_a-z]+|bf16|fp16|fp32|f16|f32|mxfp4|gsq|rco|poly|gguf|imatrix)$`)
	paramPairRe          = regexp.MustCompile(`(?i)^\d+(?:\.\d+)?[BM]\s+A\d+(?:\.\d+)?[BM]$`)
	multiSpaceRe         = regexp.MustCompile(`\s+`)
)

// cleanLocalModelDisplayName strips technical GGUF quantization, split-shard,
// and build-tag suffixes to produce a concise human-readable model name.
// For example:
//
//	"Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf" -> "Qwen4 35B-A3B"
//	"Spark-X2.6-4B-Q4_K_M.gguf" -> "Spark X2.6 4B"
func cleanLocalModelDisplayName(raw string) string {
	base := strings.TrimSpace(raw)
	if strings.HasSuffix(strings.ToLower(base), ".gguf") {
		base = base[:len(base)-5]
	}
	base = cleanTrailingShardRe.ReplaceAllString(base, "")
	base = strings.TrimSpace(base)
	if base == "" {
		return raw
	}
	parts := strings.FieldsFunc(base, func(r rune) bool {
		return r == '-' || r == ' '
	})
	tokens := make([]string, 0, len(parts))
	for _, tok := range parts {
		if tok == "" {
			continue
		}
		if cleanTechTokenRe.MatchString(tok) {
			continue
		}
		tokens = append(tokens, tok)
	}
	if len(tokens) == 0 {
		return base
	}
	// Rejoin MoE parameter pairs like "35B" + "A3B" -> "35B-A3B".
	merged := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		if i+1 < len(tokens) && paramPairRe.MatchString(tokens[i]+" "+tokens[i+1]) {
			merged = append(merged, tokens[i]+"-"+tokens[i+1])
			i++
			continue
		}
		merged = append(merged, tokens[i])
	}
	out := strings.TrimSpace(multiSpaceRe.ReplaceAllString(strings.Join(merged, " "), " "))
	if out == "" {
		return base
	}
	return out
}

func (l *Library) currentInstanceBaseDir() string {
	if tool := l.currentTool(); tool != nil && strings.TrimSpace(tool.BaseDirectory) != "" {
		if abs, err := filepath.Abs(tool.BaseDirectory); err == nil {
			if canon, err := filepath.EvalSymlinks(abs); err == nil {
				return canon
			}
			return abs
		}
	}
	return ""
}

func isWithinDirectory(target, root string) bool {
	if root == "" || target == "" {
		return false
	}
	tCanon := target
	if c, err := filepath.EvalSymlinks(target); err == nil {
		tCanon = c
	}
	rCanon := root
	if c, err := filepath.EvalSymlinks(root); err == nil {
		rCanon = c
	}
	rel, err := filepath.Rel(rCanon, tCanon)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

func isValidGGUFFile(filePath string) (uint64, bool) {
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() || info.Size() < 4 {
		return 0, false
	}
	f, err := os.Open(filePath)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := f.Read(magic[:]); err != nil {
		return 0, false
	}
	if string(magic[:]) != "GGUF" {
		return 0, false
	}
	return uint64(info.Size()), true
}

func shortPathHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func sanitizeLocalModelIDSegment(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "model"
	}
	if len(out) > 40 {
		out = strings.TrimRight(out[:40], "-")
	}
	return out
}

func classifySiblingMemoryFit(estBytes, softBudget, hardCeiling uint64) string {
	if softBudget == 0 || hardCeiling == 0 || estBytes == 0 {
		return "unknown"
	}
	if estBytes <= softBudget {
		return "comfortable"
	}
	if estBytes <= hardCeiling {
		return "tight"
	}
	return "exceeds"
}

// augmentDiscoverWithSiblingLingerModels cleans candidate display names and
// merges read-only GGUF models already downloaded in sibling Linger
// installations (for example ~/.simplexai/runtime/localmodels/models) while
// excluding this instance's own managed directory and deduplicating clones.
func (l *Library) augmentDiscoverWithSiblingLingerModels(
	ctx context.Context,
	res *wire.LocalModelImportDiscoverResult,
	req LocalImportDiscoverRequest,
) {
	home, _ := os.UserHomeDir()
	l.augmentDiscoverWithSiblingLingerModelsWithHome(ctx, res, req, home)
}

func (l *Library) augmentDiscoverWithSiblingLingerModelsWithHome(
	ctx context.Context,
	res *wire.LocalModelImportDiscoverResult,
	req LocalImportDiscoverRequest,
	home string,
) {
	if res == nil {
		return
	}
	for i := range res.Candidates {
		if cleaned := cleanLocalModelDisplayName(res.Candidates[i].DisplayName); cleaned != "" {
			res.Candidates[i].DisplayName = cleaned
		}
	}
	mode := strings.TrimSpace(req.Mode)
	includeTier1 := req.IncludeTier1 == nil || *req.IncludeTier1
	if (mode != "" && mode != "auto") || !includeTier1 || home == "" {
		return
	}

	ownBaseDir := l.currentInstanceBaseDir()

	managedByPath := map[string]string{}
	if snap := l.Snapshot(); snap != nil {
		for _, m := range snap.Models {
			if m.LocalImport == nil || strings.TrimSpace(m.LocalImport.PrimaryPath) == "" {
				continue
			}
			p := m.LocalImport.PrimaryPath
			canon, err := filepath.EvalSymlinks(p)
			if err != nil {
				canon = p
			}
			managedByPath[canon] = m.ID
			managedByPath[p] = m.ID
		}
	}

	seenCanon := map[string]struct{}{}
	seenModelSig := map[string]struct{}{}
	for _, c := range res.Candidates {
		if c.CanonicalPath != "" {
			seenCanon[c.CanonicalPath] = struct{}{}
		}
		if c.PrimaryPath != "" {
			seenCanon[c.PrimaryPath] = struct{}{}
		}
		sig := strings.ToLower(strings.TrimSpace(cleanLocalModelDisplayName(c.DisplayName))) + ":" + strconv.FormatUint(c.WeightsBytes, 10)
		seenModelSig[sig] = struct{}{}
	}

	poolSoft := res.Host.PoolSoftBudgetBytes
	poolHard := res.Host.PoolHardCeilingBytes

	type siblingSource struct {
		kind  string
		label string
		roots []string
	}
	siblingSources := []siblingSource{
		{
			kind:  "linger",
			label: "Linger",
			roots: []string{
				filepath.Join(home, ".simplexai", "runtime", "localmodels", "models"),
				filepath.Join(home, ".linger", "runtime", "localmodels", "models"),
			},
		},
		{
			kind:  "linger_canary",
			label: "Linger Canary",
			roots: []string{
				filepath.Join(home, ".linger-canary", "runtime", "localmodels", "models"),
			},
		},
		{
			kind:  "linger_qwen4",
			label: "Linger",
			roots: []string{
				filepath.Join(home, ".linger-qwen4", "runtime", "localmodels", "models"),
			},
		},
	}

	var siblingCandidates []wire.LocalModelDiscoverCandidate
	var siblingWireSources []wire.LocalModelDiscoverSource
	maxDepth := 6
	if req.MaxDepth != nil && *req.MaxDepth > 0 && *req.MaxDepth <= 10 {
		maxDepth = int(*req.MaxDepth)
	}

	for _, src := range siblingSources {
		if ctx.Err() != nil {
			break
		}
		existingRoots := make([]string, 0, len(src.roots))
		for _, r := range src.roots {
			if isWithinDirectory(r, ownBaseDir) {
				continue
			}
			if info, err := os.Stat(r); err == nil && info.IsDir() {
				existingRoots = append(existingRoots, r)
			}
		}
		if len(existingRoots) == 0 {
			continue
		}
		var count uint64
		for _, root := range existingRoots {
			rootDepth := strings.Count(filepath.Clean(root), string(filepath.Separator))
			dirMmprojs := map[string][]wire.LocalModelDiscoverMmprojCandidate{}
			var ggufFiles []string
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil || ctx.Err() != nil {
					return nil
				}
				if d.IsDir() {
					depth := strings.Count(filepath.Clean(p), string(filepath.Separator)) - rootDepth
					if depth > maxDepth || strings.HasPrefix(d.Name(), ".git") {
						return filepath.SkipDir
					}
					return nil
				}
				lower := strings.ToLower(d.Name())
				if !strings.HasSuffix(lower, ".gguf") {
					return nil
				}
				if strings.Contains(lower, "mmproj") {
					if sz, ok := isValidGGUFFile(p); ok {
						dir := filepath.Dir(p)
						dirMmprojs[dir] = append(dirMmprojs[dir], wire.LocalModelDiscoverMmprojCandidate{
							Path:        p,
							SizeBytes:   sz,
							Recommended: len(dirMmprojs[dir]) == 0,
						})
					}
					return nil
				}
				ggufFiles = append(ggufFiles, p)
				return nil
			})

			sort.Strings(ggufFiles)
			seenShardGroup := map[string]struct{}{}
			for _, p := range ggufFiles {
				if isWithinDirectory(p, ownBaseDir) {
					continue
				}
				var shardCount uint64 = 1
				var missingShards []string
				var totalBytes uint64
				if m := siblingShardRe.FindStringSubmatch(p); len(m) == 3 {
					idx, _ := strconv.Atoi(m[1])
					total, _ := strconv.Atoi(m[2])
					prefix := p[:len(p)-len(m[0])]
					if _, dup := seenShardGroup[prefix]; dup {
						continue
					}
					seenShardGroup[prefix] = struct{}{}
					shardCount = uint64(max(1, total))
					if idx != 1 {
						firstShard := fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, 1, total)
						if _, err := os.Stat(firstShard); err == nil {
							p = firstShard
						}
					}
					for s := 1; s <= total; s++ {
						sp := fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, s, total)
						if sz, ok := isValidGGUFFile(sp); ok {
							totalBytes += sz
						} else {
							missingShards = append(missingShards, filepath.Base(sp))
						}
					}
				} else {
					sz, ok := isValidGGUFFile(p)
					if !ok || sz < 1<<20 {
						continue
					}
					totalBytes = sz
				}
				canon, err := filepath.EvalSymlinks(p)
				if err != nil {
					canon = p
				}
				if _, dup := seenCanon[canon]; dup {
					continue
				}
				base := filepath.Base(p)
				displayName := cleanLocalModelDisplayName(base)
				sig := strings.ToLower(strings.TrimSpace(displayName)) + ":" + strconv.FormatUint(totalBytes, 10)
				if _, dupSig := seenModelSig[sig]; dupSig {
					continue
				}
				seenCanon[canon] = struct{}{}
				seenModelSig[sig] = struct{}{}

				quant := "GGUF"
				if m := siblingQuantRe.FindStringSubmatch(base); len(m) > 1 {
					quant = strings.ToUpper(m[1])
				}
				if missingShards == nil {
					missingShards = []string{}
				}
				mmCands := dirMmprojs[filepath.Dir(p)]
				if mmCands == nil {
					mmCands = []wire.LocalModelDiscoverMmprojCandidate{}
				}
				var mmPath string
				var mmBytes uint64
				if len(mmCands) > 0 {
					mmPath = mmCands[0].Path
					mmBytes = mmCands[0].SizeBytes
				}
				estMem := uint64(float64(totalBytes)*1.2) + (800 << 20)
				importable := len(missingShards) == 0
				unimportableReason := ""
				if len(missingShards) > 0 {
					unimportableReason = "incomplete_shards"
				}
				managedID, alreadyManaged := managedByPath[canon]
				if !alreadyManaged {
					managedID, alreadyManaged = managedByPath[p]
				}
				siblingCandidates = append(siblingCandidates, wire.LocalModelDiscoverCandidate{
					CandidateID:          "cand-" + shortPathHash(canon),
					SourceKind:           src.kind,
					SourceLabel:          src.label,
					DisplayName:          displayName,
					SuggestedModelID:     "local-" + sanitizeLocalModelIDSegment(displayName) + "-" + shortPathHash(canon)[:6],
					PrimaryPath:          p,
					CanonicalPath:        canon,
					AlternatePaths:       []string{},
					Files:                []wire.LocalModelDiscoverFile{{Path: p, SizeBytes: totalBytes, Role: "weights"}},
					Sharded:              shardCount > 1,
					ShardCount:           max(uint64(1), shardCount),
					MissingShards:        missingShards,
					MmprojPath:           mmPath,
					MmprojBytes:          mmBytes,
					MmprojCandidates:     mmCands,
					WeightsBytes:         totalBytes,
					Quant:                quant,
					EstimatedMemoryBytes: estMem,
					MemoryEstimateBasis:  "rough_1.2x_plus_0.8gb",
					MemoryStatus:         classifySiblingMemoryFit(estMem, poolSoft, poolHard),
					Importable:           importable,
					UnimportableReason:   unimportableReason,
					AlreadyManaged:       alreadyManaged,
					ManagedModelID:       managedID,
				})
				count++
			}
		}
		if count > 0 || src.kind == "linger" {
			siblingWireSources = append(siblingWireSources, wire.LocalModelDiscoverSource{
				Kind:           src.kind,
				Label:          src.label,
				Roots:          existingRoots,
				Found:          true,
				CandidateCount: count,
			})
		}
	}

	if len(siblingCandidates) > 0 {
		res.Candidates = append(siblingCandidates, res.Candidates...)
	}
	if len(siblingWireSources) > 0 {
		res.Sources = append(siblingWireSources, res.Sources...)
	}
}
