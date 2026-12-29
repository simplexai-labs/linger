package localmodels

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestCleanLocalModelDisplayName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf", "Qwen4 35B-A3B"},
		{"Spark-X2.6-4B-Q4_K_M.gguf", "Spark X2.6 4B"},
		{"gemma-3-4b-it-q4_k_m.gguf", "gemma 3 4b it"},
		{"DeepSeek-R1-Distill-Qwen-8B-Q5_K_M.gguf", "DeepSeek R1 Distill Qwen 8B"},
	}
	for _, tc := range cases {
		if got := cleanLocalModelDisplayName(tc.in); got != tc.want {
			t.Errorf("cleanLocalModelDisplayName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func writeFakeGGUF(t *testing.T, p string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("GGUF")); err != nil {
		t.Fatal(err)
	}
	if size > 4 {
		if err := f.Truncate(int64(size)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAugmentDiscoverWithSiblingLingerModels(t *testing.T) {
	fakeHome := t.TempDir()

	// Production Linger models (Spark + sharded Qwen4 + mmproj)
	prodDir := filepath.Join(fakeHome, ".simplexai", "runtime", "localmodels", "models", "models")
	writeFakeGGUF(t, filepath.Join(prodDir, "Spark-X2.6-4B-Q4_K_M.gguf"), 2<<20)
	qwenDir := filepath.Join(prodDir, "qwen4-35b-a3b-gsq-iq3xxs-poly")
	writeFakeGGUF(t, filepath.Join(qwenDir, "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf"), 3<<20)
	writeFakeGGUF(t, filepath.Join(qwenDir, "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00002-of-00002.gguf"), 2<<20)
	writeFakeGGUF(t, filepath.Join(qwenDir, "mmproj-Qwen4-35B-A3B-Q8_0.gguf"), 1<<20)

	// Duplicate clone in ~/.linger-qwen4 must be deduplicated.
	cloneDir := filepath.Join(fakeHome, ".linger-qwen4", "runtime", "localmodels", "models", "models")
	writeFakeGGUF(t, filepath.Join(cloneDir, "Spark-X2.6-4B-Q4_K_M.gguf"), 2<<20)
	cloneQwen := filepath.Join(cloneDir, "qwen4-35b-a3b-gsq-iq3xxs-poly")
	writeFakeGGUF(t, filepath.Join(cloneQwen, "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf"), 3<<20)
	writeFakeGGUF(t, filepath.Join(cloneQwen, "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00002-of-00002.gguf"), 2<<20)

	lib := &Library{jobDirectory: filepath.Join(t.TempDir(), "jobs")}
	res := wire.LocalModelImportDiscoverResult{
		Mode:       "auto",
		Sources:    []wire.LocalModelDiscoverSource{},
		Candidates: []wire.LocalModelDiscoverCandidate{},
		Warnings:   []wire.LocalModelDiscoverWarning{},
	}
	lib.augmentDiscoverWithSiblingLingerModelsWithHome(
		context.Background(),
		&res,
		LocalImportDiscoverRequest{Mode: "auto"},
		fakeHome,
	)

	if len(res.Candidates) != 2 {
		t.Fatalf("expected exactly 2 deduplicated candidates, got %d: %+v", len(res.Candidates), res.Candidates)
	}
	byName := map[string]wire.LocalModelDiscoverCandidate{}
	for _, c := range res.Candidates {
		if c.MemoryEstimateBasis != "rough_1.2x_plus_0.8gb" {
			t.Errorf("candidate %q memory_estimate_basis = %q, want rough_1.2x_plus_0.8gb", c.DisplayName, c.MemoryEstimateBasis)
		}
		byName[c.DisplayName] = c
	}

	qwen, ok := byName["Qwen4 35B-A3B"]
	if !ok {
		t.Fatalf("missing Qwen4 35B-A3B in %+v", byName)
	}
	if qwen.WeightsBytes != 5<<20 || qwen.ShardCount != 2 || qwen.SourceLabel != "Linger" || qwen.MmprojPath == "" {
		t.Fatalf("unexpected Qwen4 metadata: %+v", qwen)
	}

	spark, ok := byName["Spark X2.6 4B"]
	if !ok {
		t.Fatalf("missing Spark X2.6 4B in %+v", byName)
	}
	if spark.WeightsBytes != 2<<20 || spark.ShardCount != 1 || spark.SourceLabel != "Linger" {
		t.Fatalf("unexpected Spark metadata: %+v", spark)
	}
}
