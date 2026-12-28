package localtools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUIStateLedgerSanitizesURLsAndBoundsMemos(t *testing.T) {
	if got := SanitizeLedgerPageURL("https://user:secret@example.com:8443/app/order?token=abc123#frag"); got != "https://example.com:8443/app/order" {
		t.Fatalf("SanitizeLedgerPageURL leaked credentials or query: %q", got)
	}
	if got := SanitizeLedgerPageURL("javascript:alert(1)"); got != "" {
		t.Fatalf("javascript URL must be rejected, got %q", got)
	}

	var l uiStateLedger
	// Empty ledger emits nothing (keeps ordinary turns clean).
	if block := l.FormatBlock(nil); block != "" {
		t.Fatalf("empty ledger should emit empty string, got %q", block)
	}

	l.RecordPageURL("https://shop.example.com/cart?session=secret")
	l.RecordDesktopWindow(42, 700, "TextEdit")
	if err := l.SetMemo("total", "5192"); err != nil {
		t.Fatalf("SetMemo failed: %v", err)
	}
	if err := l.SetMemo("auth_leak", "Authorization: Bearer sk-live-secret-token-9999999999"); err != nil {
		t.Fatalf("SetMemo secret test failed: %v", err)
	}
	if err := l.SetMemo("utf8_cap", strings.Repeat("\u4f60\u597d\U0001f680", 40)); err != nil {
		t.Fatalf("SetMemo utf8 test failed: %v", err)
	}
	if err := l.SetPlan([]uiPlanStep{
		{Step: "Check site A", Status: "completed"},
		{Step: "Compare site B", Status: "in_progress"},
		{Step: "Save summary", Status: "pending"},
	}); err != nil {
		t.Fatalf("SetPlan failed: %v", err)
	}
	if err := l.SetMemo("bad key!", "x"); err == nil {
		t.Fatal("expected invalid memo key error")
	}

	block := l.FormatBlock(&verifiedFileReceipt{Verified: true, Path: "/tmp/out.txt", SizeBytes: 42})
	if !utf8.ValidString(block) {
		t.Fatalf("FormatBlock emitted invalid UTF-8 after byte truncation: %q", block)
	}
	if len(block) > maxLedgerTotalBytes {
		t.Fatalf("FormatBlock exceeded maxLedgerTotalBytes=%d: %d", maxLedgerTotalBytes, len(block))
	}
	if !strings.HasPrefix(block, "<ui_state_ledger>\n") || !strings.HasSuffix(block, "\n</ui_state_ledger>") {
		t.Fatalf("malformed ledger block: %q", block)
	}
	if strings.Contains(block, "session=secret") || strings.Contains(block, "sk-live-secret-token-9999999999") {
		t.Fatalf("ledger leaked secret: %q", block)
	}
	for _, want := range []string{
		"desktop: app=TextEdit pid=42 window_id=700",
		"page: https://shop.example.com/cart",
		"file_receipt: path=/tmp/out.txt verified=true size_bytes=42",
		"plan: [x] 1.Check site A | [>] 2.Compare site B | [ ] 3.Save summary",
		"memo.total=5192",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("ledger missing %q in:\n%s", want, block)
		}
	}

	if err := l.SetPlan(nil); err != nil {
		t.Fatalf("clear plan failed: %v", err)
	}
	if strings.Contains(l.FormatBlock(nil), "plan:") {
		t.Fatalf("cleared plan persisted in block: %s", l.FormatBlock(nil))
	}

	l.Reset()
	if block := l.FormatBlock(nil); block != "" {
		t.Fatalf("Reset did not clear ledger: %q", block)
	}
}
