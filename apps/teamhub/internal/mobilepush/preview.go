package mobilepush

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/hkdf"
)

const (
	// PreviewEnvelopeVersion is the single-byte version prefix of every sealed
	// push preview envelope.
	PreviewEnvelopeVersion byte = 0x01
	// PreviewHKDFInfo binds HKDF-SHA256 derivation to push preview envelopes.
	PreviewHKDFInfo = "linger-push-preview/1"
	// MaxPreviewPlaintextBytes bounds the UTF-8 JSON plaintext inside an
	// encrypted push preview so the complete APNs/FCM payload stays well under
	// the 4096-byte provider limit.
	MaxPreviewPlaintextBytes = 600

	maxPreviewTitleRunes    = 48
	maxPreviewSubtitleRunes = 48
	maxPreviewSnippetRunes  = 120
	pushPublicKeyEncodedLen = 43
)

// StaticDH computes X25519(host_static_priv, peerPublic) for binding sealed
// push previews to the computer's pinned static identity.
type StaticDH func(peerPublic []byte) ([]byte, error)

// PreviewPayload is the decrypted JSON payload displayed on the phone lock
// screen after native local decryption.
type PreviewPayload struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Body     string `json:"body"`
}

// ValidatePushPublicKey checks that raw is a 32-byte non-contributory-safe
// X25519 public key.
func ValidatePushPublicKey(raw []byte) error {
	if len(raw) != curve25519.PointSize {
		return fmt.Errorf("push public key has %d bytes, want %d", len(raw), curve25519.PointSize)
	}
	if isAllZero(raw) {
		return errors.New("push public key is all zero")
	}
	var probe [curve25519.ScalarSize]byte
	probe[0] = 9
	shared, err := curve25519.X25519(probe[:], raw)
	if err != nil || isAllZero(shared) {
		return errors.New("push public key is invalid on Curve25519")
	}
	return nil
}

// ParsePushPublicKey parses a 43-character unpadded base64url X25519 public key.
func ParsePushPublicKey(encoded string) ([]byte, error) {
	if len(encoded) != pushPublicKeyEncodedLen {
		return nil, fmt.Errorf("push public key must be %d base64url characters", pushPublicKeyEncodedLen)
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode push public key: %w", err)
	}
	if err := ValidatePushPublicKey(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// SealPreview encrypts payload into a stateless end-to-end encrypted push
// preview envelope readable only by the holder of pushPub's private key and
// authenticated to this computer's static key and handle/kind AAD.
func SealPreview(staticDH StaticDH, pushPub []byte, handle Handle, kind string, payload PreviewPayload) (string, error) {
	if staticDH == nil {
		return "", errors.New("host static DH is unavailable")
	}
	ekPriv := make([]byte, curve25519.ScalarSize)
	if _, err := io.ReadFull(rand.Reader, ekPriv); err != nil {
		return "", fmt.Errorf("generate ephemeral key: %w", err)
	}
	return sealPreviewWithEphemeral(staticDH, pushPub, ekPriv, handle, kind, payload)
}

func sealPreviewWithEphemeral(staticDH StaticDH, pushPub, ekPriv []byte, handle Handle, kind string, payload PreviewPayload) (string, error) {
	if staticDH == nil {
		return "", errors.New("host static DH is unavailable")
	}
	if err := ValidatePushPublicKey(pushPub); err != nil {
		return "", err
	}
	if len(ekPriv) != curve25519.ScalarSize {
		return "", fmt.Errorf("ephemeral key has %d bytes, want %d", len(ekPriv), curve25519.ScalarSize)
	}
	ekPub, err := curve25519.X25519(ekPriv, curve25519.Basepoint)
	if err != nil {
		return "", fmt.Errorf("derive ephemeral public key: %w", err)
	}
	dh1, err := curve25519.X25519(ekPriv, pushPub)
	if err != nil || isAllZero(dh1) {
		return "", errors.New("ephemeral dh failed")
	}
	dh2, err := staticDH(pushPub)
	if err != nil || len(dh2) != curve25519.PointSize || isAllZero(dh2) {
		return "", errors.New("static dh failed")
	}
	plain, err := marshalBoundedPreview(payload)
	if err != nil {
		return "", err
	}
	key, nonce, err := derivePreviewKeyNonce(dh1, dh2, ekPub, pushPub)
	if err != nil {
		return "", err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return "", err
	}
	aad := previewAAD(handle, kind)
	sealed := aead.Seal(nil, nonce, plain, aad)
	raw := make([]byte, 0, 1+len(ekPub)+len(sealed))
	raw = append(raw, PreviewEnvelopeVersion)
	raw = append(raw, ekPub...)
	raw = append(raw, sealed...)
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func derivePreviewKeyNonce(dh1, dh2, ekPub, pushPub []byte) (key, nonce []byte, err error) {
	ikm := make([]byte, 0, len(dh1)+len(dh2))
	ikm = append(ikm, dh1...)
	ikm = append(ikm, dh2...)
	salt := make([]byte, 0, len(ekPub)+len(pushPub))
	salt = append(salt, ekPub...)
	salt = append(salt, pushPub...)
	okm := make([]byte, chacha20poly1305.KeySize+chacha20poly1305.NonceSize)
	if _, err := io.ReadFull(hkdf.New(sha256.New, ikm, salt, []byte(PreviewHKDFInfo)), okm); err != nil {
		return nil, nil, err
	}
	return okm[:chacha20poly1305.KeySize], okm[chacha20poly1305.KeySize:], nil
}

func previewAAD(handle Handle, kind string) []byte {
	return []byte(handle.HostID + "|" + handle.RoomID + "|" + handle.EventID + "|" + kind)
}

func isAllZero(data []byte) bool {
	var acc byte
	for _, b := range data {
		acc |= b
	}
	return acc == 0
}

func marshalBoundedPreview(payload PreviewPayload) ([]byte, error) {
	p := PreviewPayload{
		Title:    truncateRunes(collapseWhitespace(payload.Title), maxPreviewTitleRunes),
		Subtitle: truncateRunes(collapseWhitespace(payload.Subtitle), maxPreviewSubtitleRunes),
		Body:     collapseWhitespace(payload.Body),
	}
	if p.Title == "" || p.Body == "" {
		return nil, errors.New("preview title and body are required")
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if len(encoded) <= MaxPreviewPlaintextBytes {
		return encoded, nil
	}
	// Binary-search the longest rune prefix of Body whose JSON encoding fits
	// within MaxPreviewPlaintextBytes.
	runes := []rune(p.Body)
	lo, hi := 1, len(runes)
	best := []byte(nil)
	for lo <= hi {
		mid := (lo + hi) / 2
		candidate := p
		if mid < len(runes) {
			candidate.Body = string(runes[:mid]) + "…"
		} else {
			candidate.Body = string(runes)
		}
		b, err := json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if len(b) <= MaxPreviewPlaintextBytes {
			best = b
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if len(best) == 0 {
		return nil, errors.New("preview payload exceeds byte budget")
	}
	return best, nil
}

func isChineseLanguage(language string) bool {
	lower := strings.ToLower(strings.TrimSpace(language))
	return lower == "zh" || strings.HasPrefix(lower, "zh-") || strings.HasPrefix(lower, "zh_")
}

// BuildMessagePreview builds the localized lock-screen preview for a Room
// message or decision card.
func BuildMessagePreview(facts store.GetMobilePushMessageRow, target store.ListPushTargetsForRoomRow, kind string) PreviewPayload {
	zh := isChineseLanguage(target.PushLanguage)
	direct := facts.DirectHumanActorID != ""
	author := collapseWhitespace(facts.AuthorDisplayName)
	if author == "" {
		author = "Linger"
	}
	room := collapseWhitespace(facts.RoomName)
	if room == "" {
		room = "Linger"
	}
	title := room
	if direct {
		title = author
	}

	if kind == KindDecision {
		subtitle := "Needs your decision"
		if zh {
			subtitle = "\u9700\u8981\u4f60\u786e\u8ba4"
		}
		summary := sanitizePreviewText(facts.DecisionSummary)
		if summary == "" {
			summary = sanitizePreviewText(facts.CardTitle)
		}
		if summary == "" {
			summary = extractMessageSnippet(facts, zh)
		}
		if summary == "" {
			if zh {
				summary = "\u9700\u8981\u4f60\u505a\u51b3\u5b9a"
			} else {
				summary = "Needs your decision"
			}
		}
		summary = truncateRunes(summary, maxPreviewSnippetRunes)
		body := summary
		if !direct {
			body = formatAuthorLine(author, summary, zh)
		}
		return PreviewPayload{Title: title, Subtitle: subtitle, Body: body}
	}

	snippet := truncateRunes(extractMessageSnippet(facts, zh), maxPreviewSnippetRunes)
	if direct {
		return PreviewPayload{Title: title, Body: snippet}
	}
	body := formatAuthorLine(author, snippet, zh)
	switch {
	case slices.Contains(facts.MentionedActorIds, target.HumanActorID):
		if zh {
			body = "[\u63d0\u5230\u4f60] " + body
		} else {
			body = "[Mentioned] " + body
		}
	case slices.Contains(facts.RepliedActorIds, target.HumanActorID):
		if zh {
			body = "[\u56de\u590d\u4f60] " + body
		} else {
			body = "[Reply] " + body
		}
	}
	return PreviewPayload{Title: title, Body: body}
}

// BuildVerificationPreview builds the localized lock-screen preview for a
// browser verification / takeover alert.
func BuildVerificationPreview(roomName, agentName string, isDirect bool, origin, appName, language string) PreviewPayload {
	zh := isChineseLanguage(language)
	author := collapseWhitespace(agentName)
	if author == "" {
		author = "Linger"
	}
	room := collapseWhitespace(roomName)
	if room == "" {
		room = "Linger"
	}
	title := room
	if isDirect {
		title = author
	}
	subtitle := "Web verification needed"
	if zh {
		subtitle = "\u9700\u8981\u63a5\u7ba1\u7f51\u9875\u9a8c\u8bc1"
	}
	hostOrApp := extractHostOrApp(origin)
	if hostOrApp == "" {
		hostOrApp = collapseWhitespace(appName)
	}
	var action string
	if zh {
		if hostOrApp != "" {
			action = "\u8bf7\u63a5\u7ba1\u5b8c\u6210\u9a8c\u8bc1\uff08" + hostOrApp + "\uff09"
		} else {
			action = "\u8bf7\u63a5\u7ba1\u5b8c\u6210\u9a8c\u8bc1"
		}
	} else {
		if hostOrApp != "" {
			action = "Take over to verify (" + hostOrApp + ")"
		} else {
			action = "Take over to verify"
		}
	}
	body := action
	if !isDirect {
		body = formatAuthorLine(author, action, zh)
	}
	return PreviewPayload{Title: title, Subtitle: subtitle, Body: body}
}

// BuildRunFailedPreview builds the localized lock-screen preview for a chat
// Run that terminated abnormally as failed without delivering a reply.
func BuildRunFailedPreview(roomName, agentName string, isDirect bool, language string) PreviewPayload {
	zh := isChineseLanguage(language)
	author := collapseWhitespace(agentName)
	if author == "" {
		author = "Linger"
	}
	room := collapseWhitespace(roomName)
	if room == "" {
		room = "Linger"
	}
	title := room
	if isDirect {
		title = author
	}
	msg := "Couldn't finish this task. Tap to view."
	if zh {
		msg = "\u4efb\u52a1\u672a\u80fd\u5b8c\u6210\uff0c\u70b9\u51fb\u67e5\u770b\u8be6\u60c5"
	}
	body := msg
	if !isDirect {
		body = formatAuthorLine(author, msg, zh)
	}
	return PreviewPayload{Title: title, Body: body}
}

// BuildMeetingSummaryPreview builds the localized lock-screen preview when a
// recording's quick notes finish generating.
func BuildMeetingSummaryPreview(meetingTitle, language string) PreviewPayload {
	zh := isChineseLanguage(language)
	subtitle := "Meeting notes ready"
	if zh {
		subtitle = "\u4f1a\u8bae\u7eaa\u8981\u5df2\u751f\u6210"
	}
	cleanedTitle := truncateRunes(sanitizePreviewText(meetingTitle), 60)
	var body string
	if zh {
		if cleanedTitle != "" {
			body = cleanedTitle + " \u00b7 \u70b9\u51fb\u67e5\u770b\u8981\u70b9\u4e0e\u5f85\u529e"
		} else {
			body = "\u70b9\u51fb\u67e5\u770b\u5b8c\u6574\u7eaa\u8981\u4e0e\u5f85\u529e"
		}
	} else {
		if cleanedTitle != "" {
			body = cleanedTitle + " \u00b7 Tap to view summary and action items"
		} else {
			body = "Tap to view summary and action items"
		}
	}
	return PreviewPayload{Title: "Linger", Subtitle: subtitle, Body: body}
}

func formatAuthorLine(author, text string, zh bool) string {
	if zh {
		return author + "\uff1a" + text
	}
	return author + ": " + text
}

func extractHostOrApp(raw string) string {
	trimmed := collapseWhitespace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		if parsed, err := url.Parse(trimmed); err == nil && parsed.Host != "" {
			return parsed.Hostname()
		}
	}
	return truncateRunes(trimmed, 48)
}

type previewSegment struct {
	Type      string `json:"type"`
	Content   string `json:"content"`
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
	RootPath  string `json:"root_path"`
}

func extractMessageSnippet(facts store.GetMobilePushMessageRow, zh bool) string {
	var textParts []string
	var fallback string
	if len(facts.MessageSegments) > 0 {
		var segments []previewSegment
		if json.Unmarshal(facts.MessageSegments, &segments) == nil {
			for _, seg := range segments {
				switch seg.Type {
				case "text":
					if cleaned := sanitizePreviewText(seg.Content); cleaned != "" {
						textParts = append(textParts, cleaned)
					}
				case "reference":
					if name := collapseWhitespace(seg.Content); name != "" {
						if !strings.HasPrefix(name, "@") {
							name = "@" + name
						}
						textParts = append(textParts, name)
					}
				case "document":
					if fallback == "" {
						label := collapseWhitespace(seg.Content)
						fallback = formatDocumentFallback(label, zh)
					}
				case "file":
					if fallback == "" {
						name := collapseWhitespace(seg.Filename)
						if name == "" {
							name = collapseWhitespace(facts.FirstAttachmentFilename)
						}
						if name == "" {
							name = collapseWhitespace(seg.Content)
						}
						mediaType := strings.TrimSpace(seg.MediaType)
						if mediaType == "" {
							mediaType = strings.TrimSpace(facts.FirstAttachmentMediaType)
						}
						fallback = formatAttachmentFallback(name, mediaType, zh)
					}
				case "artifact_tree":
					if fallback == "" {
						name := collapseWhitespace(seg.RootPath)
						if name == "" {
							name = collapseWhitespace(seg.Content)
						}
						fallback = formatAttachmentFallback(name, "", zh)
					}
				case "html_fragment":
					if fallback == "" {
						if label := collapseWhitespace(seg.Content); label != "" {
							fallback = label
						}
					}
				}
			}
		}
	}
	if joined := collapseWhitespace(strings.Join(textParts, " ")); joined != "" {
		return joined
	}
	if fallback != "" {
		return fallback
	}
	if facts.FirstAttachmentFilename != "" || facts.FirstAttachmentMediaType != "" {
		return formatAttachmentFallback(facts.FirstAttachmentFilename, facts.FirstAttachmentMediaType, zh)
	}
	if cleaned := sanitizePreviewText(facts.MessageBody); cleaned != "" {
		return cleaned
	}
	if cardTitle := sanitizePreviewText(facts.CardTitle); cardTitle != "" {
		return cardTitle
	}
	if zh {
		return "\u53d1\u6765\u4e00\u6761\u65b0\u56de\u590d"
	}
	return "Sent a new reply"
}

func formatDocumentFallback(title string, zh bool) string {
	if zh {
		if title != "" {
			return "[\u6587\u6863] " + title
		}
		return "[\u6587\u6863]"
	}
	if title != "" {
		return "[Document] " + title
	}
	return "[Document]"
}

func formatAttachmentFallback(filename, mediaType string, zh bool) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mediaType)), "image/") {
		if zh {
			return "[\u56fe\u7247]"
		}
		return "[Image]"
	}
	name := collapseWhitespace(filename)
	if zh {
		if name != "" {
			return "[\u6587\u4ef6] " + name
		}
		return "[\u6587\u4ef6]"
	}
	if name != "" {
		return "[File] " + name
	}
	return "[File]"
}

var (
	actorMentionRE = regexp.MustCompile(`\[@([^\]]+)\]\((?:user|agent):[^)]+\)`)
	markdownLinkRE = regexp.MustCompile(`!?\[([^\]]+)\]\([^)]+\)`)
	codeFenceRE    = regexp.MustCompile("(?m)^\\s*```[^\\n]*$")
	headingQuoteRE = regexp.MustCompile(`(?m)^\s*(?:#{1,6}\s+|>\s*)`)
)

func sanitizePreviewText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = actorMentionRE.ReplaceAllString(s, "@$1")
	s = markdownLinkRE.ReplaceAllString(s, "$1")
	s = codeFenceRE.ReplaceAllString(s, " ")
	s = headingQuoteRE.ReplaceAllString(s, "")
	s = strings.NewReplacer("**", "", "__", "", "~~", "", "`", "").Replace(s)
	return collapseWhitespace(s)
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := true
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(r)
		inSpace = false
	}
	return strings.TrimSpace(b.String())
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes])) + "…"
}
