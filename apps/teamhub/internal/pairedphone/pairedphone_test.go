package pairedphone

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
)

func TestNormalizeDeviceID(t *testing.T) {
	validCases := []struct {
		name  string
		input string
		want  string
		valid bool
	}{
		{name: "empty", input: "", valid: false},
		{name: "whitespace only", input: "   \t\n ", valid: false},
		{name: "uuid trimmed", input: " 550e8400-e29b-41d4-a716-446655440000 ", want: "550e8400-e29b-41d4-a716-446655440000", valid: true},
		{name: "max length 64", input: strings.Repeat("a", maxDeviceIDLength), want: strings.Repeat("a", maxDeviceIDLength), valid: true},
		{name: "printable ascii boundaries", input: "!~-._09AZaz", want: "!~-._09AZaz", valid: true},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeDeviceID(tc.input)
			if err != nil {
				t.Fatalf("normalizeDeviceID(%q) error = %v", tc.input, err)
			}
			if got.Valid != tc.valid || got.String != tc.want {
				t.Fatalf("normalizeDeviceID(%q) = (%q, %v), want (%q, %v)", tc.input, got.String, got.Valid, tc.want, tc.valid)
			}
		})
	}

	invalidCases := []struct {
		name  string
		input string
	}{
		{name: "too long", input: strings.Repeat("a", maxDeviceIDLength+1)},
		{name: "embedded space", input: "device id"},
		{name: "control char", input: "device\x00id"},
		{name: "del char", input: "device\x7fid"},
		{name: "non-ascii", input: "device-\u00e9"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizeDeviceID(tc.input); !errors.Is(err, mobilegateway.ErrBadPairRequest) {
				t.Fatalf("normalizeDeviceID(%q) error = %v, want ErrBadPairRequest", tc.input, err)
			}
		})
	}
}

func TestNewReviewInviteValidation(t *testing.T) {
	raw := bytes.Repeat([]byte{0x42}, 32)
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)

	if _, err := NewReviewInvite("short", "review@example.com", expires); err == nil {
		t.Fatal("short token must fail")
	}
	if _, err := NewReviewInvite(encoded, "   ", expires); err == nil {
		t.Fatal("blank email must fail")
	}
	if _, err := NewReviewInvite(encoded, "review@example.com", time.Time{}); err == nil {
		t.Fatal("zero expiration must fail")
	}

	invite, err := NewReviewInvite(encoded, " review@example.com ", expires)
	if err != nil {
		t.Fatalf("NewReviewInvite() error = %v", err)
	}
	if !bytes.Equal(invite.Token, raw) || invite.AccountEmail != "review@example.com" || !invite.ExpiresAt.Equal(expires) {
		t.Fatalf("unexpected review invite: %+v", invite)
	}
}

func TestMatchesReviewInvite(t *testing.T) {
	raw := bytes.Repeat([]byte{0x2a}, 32)
	wrong := bytes.Repeat([]byte{0x2b}, 32)
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)

	invite, err := NewReviewInvite(encoded, "review@example.com", expires)
	if err != nil {
		t.Fatal(err)
	}

	disabled := New(nil)
	if disabled.matchesReviewInvite(raw) {
		t.Fatal("disabled service matched a review token")
	}

	service := NewWithReviewInvite(nil, invite)
	service.now = func() time.Time { return expires.Add(-time.Minute) }
	if !service.matchesReviewInvite(raw) {
		t.Fatal("active review invite failed to match its token")
	}
	if service.matchesReviewInvite(wrong) {
		t.Fatal("active review invite matched a wrong token")
	}
	if service.matchesReviewInvite(raw[:16]) {
		t.Fatal("active review invite matched a short token")
	}

	service.now = func() time.Time { return expires }
	if service.matchesReviewInvite(raw) {
		t.Fatal("expired review invite matched its token")
	}
}
