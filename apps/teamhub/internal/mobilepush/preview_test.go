package mobilepush

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"
)

func openPreviewForTest(t *testing.T, ct string, pushPriv, hostPub []byte, handle Handle, kind string) PreviewPayload {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(ct)
	if err != nil {
		t.Fatalf("decode ct: %v", err)
	}
	if len(raw) < 1+32+chacha20poly1305.Overhead || raw[0] != PreviewEnvelopeVersion {
		t.Fatalf("invalid envelope header len=%d ver=%x", len(raw), raw[0])
	}
	ekPub := raw[1:33]
	pushPub, err := curve25519.X25519(pushPriv, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	dh1, err := curve25519.X25519(pushPriv, ekPub)
	if err != nil {
		t.Fatal(err)
	}
	dh2, err := curve25519.X25519(pushPriv, hostPub)
	if err != nil {
		t.Fatal(err)
	}
	key, nonce, err := derivePreviewKeyNonce(dh1, dh2, ekPub, pushPub)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := aead.Open(nil, nonce, raw[33:], previewAAD(handle, kind))
	if err != nil {
		t.Fatalf("decrypt preview: %v", err)
	}
	var payload PreviewPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	return payload
}

func TestSealPreviewGoldenVectors(t *testing.T) {
	hostPriv, _ := hex.DecodeString("101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f")
	pushPriv, _ := hex.DecodeString("404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f")
	hostPub, err := curve25519.X25519(hostPriv, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	pushPub, err := ParsePushPublicKey("eaYx7t4b-cmPEgMs3q3Q56B5OY_HhriMyEbsia-FpRo")
	if err != nil {
		t.Fatal(err)
	}
	hostHash := sha256.Sum256(hostPub)
	hostID := hex.EncodeToString(hostHash[:16])
	if hostID != "1aeb44c4f0f5c20c04e3e5fd6ba8ee4d" {
		t.Fatalf("hostID = %s", hostID)
	}
	staticDH := func(peer []byte) ([]byte, error) {
		return curve25519.X25519(hostPriv, peer)
	}

	vectors := []struct {
		name    string
		ekHex   string
		roomID  string
		eventID string
		kind    string
		payload PreviewPayload
		wantCT  string
	}{
		{
			name:    "zh-CN group message without subtitle",
			ekHex:   "707172737475767778797a7b7c7d7e7f808182838485868788898a8b8c8d8e8f",
			roomID:  "room_demo_group_01",
			eventID: "event_01jxyz0001",
			kind:    KindMessage,
			payload: PreviewPayload{
				Title: "\u725b\u9a6c\u5de5\u5382",
				Body:  "[\u63d0\u5230\u4f60] \u67b6\u6784\u5de5\u7a0b\u5e08\uff1a\u9501\u5c4f\u63a8\u9001\u5951\u7ea6\u5df2\u51bb\u7ed3",
			},
			wantCT: "ASO3u4yRrgCHEfsShGeAvN8eBl-CG9_sSfV-fH3NTEgjmwb2YPkkPwogeFSC4UHbu4zHNw3m5oI7khll4vxFvYvx5-tsZvz0d9MPjKmCAYkUITtEAjf-7cjgEEelureCHy8PBeNWa7WSbNBNp3dL3UwhrE30uKwUcrDKyNd9M-g7mTiPPg9q7VDjmg8",
		},
		{
			name:    "en decision with subtitle",
			ekHex:   "909192939495969798999a9b9c9d9e9fa0a1a2a3a4a5a6a7a8a9aaabacadaeaf",
			roomID:  "room_demo_group_01",
			eventID: "event_01jxyz0002",
			kind:    KindDecision,
			payload: PreviewPayload{
				Title:    "Dev Team",
				Subtitle: "Needs your decision",
				Body:     "Architect: Approve deploy to mainland relay",
			},
			wantCT: "AZ_XrW3P9CmN0_ltWxsq-RCgU1sUiNf4-rs0mpgogLYVxBay16rNRe3u-mcvl6cQfGgCHhJtpFKd-yStEYJI9b4ZyL8k7NEtwN4KGu8hI8I_Oy7akHh2hva9NYQgMuH5pIHVIUNMkDRIihWXZO9YQiXx4SWvfckc3sIi0z-cHHmh9iG_MCTqRLgQzOYrsRvzUK5fe9p1nJciCT4",
		},
	}

	for _, tc := range vectors {
		t.Run(tc.name, func(t *testing.T) {
			ekPriv, _ := hex.DecodeString(tc.ekHex)
			handle := Handle{HostID: hostID, RoomID: tc.roomID, EventID: tc.eventID}
			ct, err := sealPreviewWithEphemeral(staticDH, pushPub, ekPriv, handle, tc.kind, tc.payload)
			if err != nil {
				t.Fatalf("sealPreviewWithEphemeral: %v", err)
			}
			if ct != tc.wantCT {
				t.Fatalf("ct mismatch:\n got: %s\nwant: %s", ct, tc.wantCT)
			}
			got := openPreviewForTest(t, ct, pushPriv, hostPub, handle, tc.kind)
			if got != tc.payload {
				t.Fatalf("roundtrip = %+v, want %+v", got, tc.payload)
			}
		})
	}
}

func TestSealPreviewRejectsTamperedAADAndInvalidKeys(t *testing.T) {
	hostPriv, _ := hex.DecodeString("101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f")
	pushPriv, _ := hex.DecodeString("404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f")
	hostPub, _ := curve25519.X25519(hostPriv, curve25519.Basepoint)
	pushPub, _ := curve25519.X25519(pushPriv, curve25519.Basepoint)
	staticDH := func(peer []byte) ([]byte, error) { return curve25519.X25519(hostPriv, peer) }
	handle := Handle{HostID: "1aeb44c4f0f5c20c04e3e5fd6ba8ee4d", RoomID: "room_1", EventID: "event_1"}

	ct, err := SealPreview(staticDH, pushPub, handle, KindMessage, PreviewPayload{Title: "Room", Body: "Hello"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(ct)
	dh1, _ := curve25519.X25519(pushPriv, raw[1:33])
	dh2, _ := curve25519.X25519(pushPriv, hostPub)
	key, nonce, _ := derivePreviewKeyNonce(dh1, dh2, raw[1:33], pushPub)
	aead, _ := chacha20poly1305.New(key)
	if _, err := aead.Open(nil, nonce, raw[33:], previewAAD(handle, KindDecision)); err == nil {
		t.Fatal("decryption succeeded with mismatched kind in AAD")
	}

	// Reject malformed and low-order public keys.
	allZero := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, err := ParsePushPublicKey(allZero); err == nil {
		t.Fatal("accepted all-zero key")
	}
	if _, err := ParsePushPublicKey("too-short"); err == nil {
		t.Fatal("accepted short key")
	}
	if _, err := ParsePushPublicKey(strings.Repeat("A", 43) + "="); err == nil {
		t.Fatal("accepted padded key")
	}
}

func TestBuildMessagePreviewFormattingAndSanitization(t *testing.T) {
	const human = "actor_human"
	zhTarget := store.ListPushTargetsForRoomRow{HumanActorID: human, PushLanguage: "zh-CN"}
	enTarget := store.ListPushTargetsForRoomRow{HumanActorID: human, PushLanguage: "en"}

	// Group message mentioning AND replying prefers [Mentioned] / zh-CN mention prefix only.
	groupBoth := store.GetMobilePushMessageRow{
		RoomName:          "\u725b\u9a6c\u5de5\u5382",
		AuthorDisplayName: "\u67b6\u6784\u5de5\u7a0b\u5e08",
		MentionedActorIds: []string{human},
		RepliedActorIds:   []string{human},
		MessageBody:       "## \u66f4\u65b0\n[@yunhe](user:actor_human) \u8bf7\u770b **\u65b9\u6848** \u4e0e [\u6587\u6863](https://example.com) `code`",
	}
	gotZH := BuildMessagePreview(groupBoth, zhTarget, KindMessage)
	if gotZH.Title != "\u725b\u9a6c\u5de5\u5382" || gotZH.Subtitle != "" ||
		gotZH.Body != "[\u63d0\u5230\u4f60] \u67b6\u6784\u5de5\u7a0b\u5e08\uff1a\u66f4\u65b0 @yunhe \u8bf7\u770b \u65b9\u6848 \u4e0e \u6587\u6863 code" {
		t.Fatalf("zh group both = %+v", gotZH)
	}
	gotEN := BuildMessagePreview(groupBoth, enTarget, KindMessage)
	if gotEN.Body != "[Mentioned] \u67b6\u6784\u5de5\u7a0b\u5e08: \u66f4\u65b0 @yunhe \u8bf7\u770b \u65b9\u6848 \u4e0e \u6587\u6863 code" {
		t.Fatalf("en group both = %+v", gotEN)
	}

	// Reply-only prefix.
	groupReply := store.GetMobilePushMessageRow{
		RoomName:          "Dev",
		AuthorDisplayName: "Architect",
		RepliedActorIds:   []string{human},
		MessageBody:       "Done.",
	}
	if got := BuildMessagePreview(groupReply, enTarget, KindMessage); got.Body != "[Reply] Architect: Done." {
		t.Fatalf("en group reply = %+v", got)
	}
	if got := BuildMessagePreview(groupReply, zhTarget, KindMessage); got.Body != "[\u56de\u590d\u4f60] Architect\uff1aDone." {
		t.Fatalf("zh group reply = %+v", got)
	}

	// Direct message uses author as title and no author prefix in body.
	direct := store.GetMobilePushMessageRow{
		RoomName:           "ignored",
		AuthorDisplayName:  "Linger",
		DirectHumanActorID: human,
		MessageBody:        "Flight confirmed.",
	}
	if got := BuildMessagePreview(direct, enTarget, KindMessage); got.Title != "Linger" || got.Body != "Flight confirmed." {
		t.Fatalf("direct preview = %+v", got)
	}

	// Image attachment fallback works on realistic persisted rows (non-empty MessageBody + file segment).
	imgOnly := store.GetMobilePushMessageRow{
		RoomName:                 "Team",
		AuthorDisplayName:        "Designer",
		MessageBody:              "mockup.png",
		MessageSegments:          []byte(`[{"type":"file","content":"mockup.png"}]`),
		FirstAttachmentFilename:  "mockup.png",
		FirstAttachmentMediaType: "image/png",
	}
	if got := BuildMessagePreview(imgOnly, zhTarget, KindMessage); got.Body != "Designer\uff1a[\u56fe\u7247]" {
		t.Fatalf("zh image fallback = %+v", got)
	}
	if got := BuildMessagePreview(imgOnly, enTarget, KindMessage); got.Body != "Designer: [Image]" {
		t.Fatalf("en image fallback = %+v", got)
	}

	// Document, file, artifact_tree, and html_fragment-only messages with non-empty MessageBody use localized fallbacks.
	docOnly := store.GetMobilePushMessageRow{
		RoomName:          "Team",
		AuthorDisplayName: "Writer",
		MessageBody:       "Q3 Launch Plan",
		MessageSegments:   []byte(`[{"type":"document","content":"Q3 Launch Plan"}]`),
	}
	if got := BuildMessagePreview(docOnly, enTarget, KindMessage); got.Body != "Writer: [Document] Q3 Launch Plan" {
		t.Fatalf("en doc fallback = %+v", got)
	}
	if got := BuildMessagePreview(docOnly, zhTarget, KindMessage); got.Body != "Writer\uff1a[\u6587\u6863] Q3 Launch Plan" {
		t.Fatalf("zh doc fallback = %+v", got)
	}

	fileOnly := store.GetMobilePushMessageRow{
		RoomName:                 "Team",
		AuthorDisplayName:        "Analyst",
		MessageBody:              "report.pdf",
		MessageSegments:          []byte(`[{"type":"file","content":"report.pdf"}]`),
		FirstAttachmentFilename:  "report.pdf",
		FirstAttachmentMediaType: "application/pdf",
	}
	if got := BuildMessagePreview(fileOnly, enTarget, KindMessage); got.Body != "Analyst: [File] report.pdf" {
		t.Fatalf("en file fallback = %+v", got)
	}

	treeOnly := store.GetMobilePushMessageRow{
		RoomName:          "Team",
		AuthorDisplayName: "Builder",
		MessageBody:       "dist/bundle",
		MessageSegments:   []byte(`[{"type":"artifact_tree","content":"dist/bundle","root_path":"dist/bundle"}]`),
	}
	if got := BuildMessagePreview(treeOnly, enTarget, KindMessage); got.Body != "Builder: [File] dist/bundle" {
		t.Fatalf("en artifact_tree fallback = %+v", got)
	}

	htmlFrag := store.GetMobilePushMessageRow{
		RoomName:          "Team",
		AuthorDisplayName: "ChartBot",
		MessageBody:       "raw-fallback",
		MessageSegments:   []byte(`[{"type":"html_fragment","content":"Latency chart"}]`),
	}
	if got := BuildMessagePreview(htmlFrag, enTarget, KindMessage); got.Body != "ChartBot: Latency chart" {
		t.Fatalf("en html_fragment fallback = %+v", got)
	}

	// Decision preview includes localized subtitle.
	dec := store.GetMobilePushMessageRow{
		RoomName:          "Dev",
		AuthorDisplayName: "Deployer",
		DecisionSummary:   "Deploy relay node",
	}
	if got := BuildMessagePreview(dec, zhTarget, KindDecision); got.Title != "Dev" || got.Subtitle != "\u9700\u8981\u4f60\u786e\u8ba4" || got.Body != "Deployer\uff1aDeploy relay node" {
		t.Fatalf("zh decision = %+v", got)
	}

	// Verification preview extracts hostname from URL.
	ver := BuildVerificationPreview("\u725b\u9a6c\u5de5\u5382", "\u67b6\u6784\u5de5\u7a0b\u5e08", false, "https://github.com/login?next=%2F", "Chrome", "zh-CN")
	if ver.Title != "\u725b\u9a6c\u5de5\u5382" || ver.Subtitle != "\u9700\u8981\u63a5\u7ba1\u7f51\u9875\u9a8c\u8bc1" || ver.Body != "\u67b6\u6784\u5de5\u7a0b\u5e08\uff1a\u8bf7\u63a5\u7ba1\u5b8c\u6210\u9a8c\u8bc1\uff08github.com\uff09" {
		t.Fatalf("zh verification = %+v", ver)
	}

	// Long CJK body is bounded within MaxPreviewPlaintextBytes cleanly on UTF-8 rune boundaries.
	longBody := strings.Repeat("\u8fd9\u662f\u4e00\u6bb5\u975e\u5e38\u957f\u7684\u4e2d\u6587\u901a\u77e5\u6458\u8981\u5185\u5bb9\u7528\u4e8e\u6d4b\u8bd5\u5b57\u8282\u622a\u65ad\u8fb9\u754c", 20)
	encoded, err := marshalBoundedPreview(PreviewPayload{Title: "\u725b\u9a6c\u5de5\u5382", Body: longBody})
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > MaxPreviewPlaintextBytes {
		t.Fatalf("encoded len %d > %d", len(encoded), MaxPreviewPlaintextBytes)
	}
	if !utf8.Valid(encoded) {
		t.Fatal("truncated preview is not valid UTF-8")
	}
}

func TestBuildMilestonePreviewsAndSealRoundtrip(t *testing.T) {
	// Run failed: direct vs group, ZH vs EN.
	directZH := BuildRunFailedPreview("ignored", "Linger", true, "zh-CN")
	if directZH.Title != "Linger" || directZH.Subtitle != "" || directZH.Body != "\u4efb\u52a1\u672a\u80fd\u5b8c\u6210\uff0c\u70b9\u51fb\u67e5\u770b\u8be6\u60c5" {
		t.Fatalf("directZH = %+v", directZH)
	}
	directEN := BuildRunFailedPreview("ignored", "Linger", true, "en")
	if directEN.Title != "Linger" || directEN.Subtitle != "" || directEN.Body != "Couldn't finish this task. Tap to view." {
		t.Fatalf("directEN = %+v", directEN)
	}
	groupZH := BuildRunFailedPreview("\u725b\u9a6c\u5de5\u5382", "\u67b6\u6784\u5de5\u7a0b\u5e08", false, "zh-CN")
	if groupZH.Title != "\u725b\u9a6c\u5de5\u5382" || groupZH.Subtitle != "" || groupZH.Body != "\u67b6\u6784\u5de5\u7a0b\u5e08\uff1a\u4efb\u52a1\u672a\u80fd\u5b8c\u6210\uff0c\u70b9\u51fb\u67e5\u770b\u8be6\u60c5" {
		t.Fatalf("groupZH = %+v", groupZH)
	}
	groupEN := BuildRunFailedPreview("Dev Team", "Architect", false, "en")
	if groupEN.Title != "Dev Team" || groupEN.Subtitle != "" || groupEN.Body != "Architect: Couldn't finish this task. Tap to view." {
		t.Fatalf("groupEN = %+v", groupEN)
	}

	// Meeting summary: titled vs untitled, ZH vs EN.
	titledZH := BuildMeetingSummaryPreview("Q3 \u4ea7\u54c1\u5468\u4f1a", "zh-CN")
	if titledZH.Title != "Linger" || titledZH.Subtitle != "\u4f1a\u8bae\u7eaa\u8981\u5df2\u751f\u6210" || titledZH.Body != "Q3 \u4ea7\u54c1\u5468\u4f1a \u00b7 \u70b9\u51fb\u67e5\u770b\u8981\u70b9\u4e0e\u5f85\u529e" {
		t.Fatalf("titledZH = %+v", titledZH)
	}
	untitledZH := BuildMeetingSummaryPreview("   ", "zh-CN")
	if untitledZH.Title != "Linger" || untitledZH.Subtitle != "\u4f1a\u8bae\u7eaa\u8981\u5df2\u751f\u6210" || untitledZH.Body != "\u70b9\u51fb\u67e5\u770b\u5b8c\u6574\u7eaa\u8981\u4e0e\u5f85\u529e" {
		t.Fatalf("untitledZH = %+v", untitledZH)
	}
	titledEN := BuildMeetingSummaryPreview("Weekly Sync", "en")
	if titledEN.Title != "Linger" || titledEN.Subtitle != "Meeting notes ready" || titledEN.Body != "Weekly Sync \u00b7 Tap to view summary and action items" {
		t.Fatalf("titledEN = %+v", titledEN)
	}
	untitledEN := BuildMeetingSummaryPreview("", "en")
	if untitledEN.Title != "Linger" || untitledEN.Subtitle != "Meeting notes ready" || untitledEN.Body != "Tap to view summary and action items" {
		t.Fatalf("untitledEN = %+v", untitledEN)
	}

	// Verify E2EE seal roundtrip with meeting_summary_* and run_failed_* handles.
	hostPriv, _ := hex.DecodeString("101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f")
	pushPriv, _ := hex.DecodeString("404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f")
	hostPub, _ := curve25519.X25519(hostPriv, curve25519.Basepoint)
	pushPub, _ := curve25519.X25519(pushPriv, curve25519.Basepoint)
	staticDH := func(peer []byte) ([]byte, error) { return curve25519.X25519(hostPriv, peer) }
	for _, tc := range []struct {
		eventID string
		payload PreviewPayload
	}{
		{"meeting_summary_abc123", titledZH},
		{"run_failed_xyz789", groupEN},
	} {
		handle := Handle{HostID: "1aeb44c4f0f5c20c04e3e5fd6ba8ee4d", RoomID: "room_1", EventID: tc.eventID}
		ct, err := SealPreview(staticDH, pushPub, handle, KindMessage, tc.payload)
		if err != nil {
			t.Fatalf("seal %s: %v", tc.eventID, err)
		}
		got := openPreviewForTest(t, ct, pushPriv, hostPub, handle, KindMessage)
		if got != tc.payload {
			t.Fatalf("roundtrip %s = %+v, want %+v", tc.eventID, got, tc.payload)
		}
	}
}
