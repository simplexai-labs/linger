package native

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

func TestEncodePiSystemSplitConfig(t *testing.T) {
	if got := EncodePiSystemSplitConfig(""); got != "" {
		t.Fatalf("EncodePiSystemSplitConfig(empty) = %q, want empty", got)
	}

	// Include a supplementary-plane emoji (4 UTF-8 bytes, 2 UTF-16 code units) to
	// verify UTF-16 length matches JavaScript String.prototype.length.
	prefix := "Static host guide \U0001F680\n\nTool guide"
	encoded := EncodePiSystemSplitConfig(prefix)
	if encoded == "" {
		t.Fatal("EncodePiSystemSplitConfig returned empty string for non-empty prefix")
	}
	var parsed piSystemSplitConfig
	if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
		t.Fatalf("unmarshal encoded split config: %v", err)
	}
	// len("Static host guide ") = 18, emoji = 2 UTF-16 units, len("\n\nTool guide") = 12 => 32.
	const wantUTF16Len = 18 + 2 + 12
	if parsed.PrefixChars != wantUTF16Len {
		t.Fatalf("PrefixChars = %d, want %d", parsed.PrefixChars, wantUTF16Len)
	}
	sum := sha256.Sum256([]byte(prefix))
	wantHex := hex.EncodeToString(sum[:])
	if parsed.PrefixSHA256 != wantHex {
		t.Fatalf("PrefixSHA256 = %q, want %q", parsed.PrefixSHA256, wantHex)
	}
}
