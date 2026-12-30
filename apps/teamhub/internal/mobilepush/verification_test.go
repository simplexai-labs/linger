package mobilepush

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"golang.org/x/crypto/curve25519"
)

func TestVerificationPresenceAndPreferences(t *testing.T) {
	now := time.Unix(100, 0)
	phone := store.ListPushTargetsForRoomRow{ID: "phone", PushDecisions: true, PushServiceUrl: "https://relay"}
	desktop, mobile := true, false
	w := &Worker{now: func() time.Time { return now }, present: func(string, string) bool { return desktop }}
	alerts := w.VerificationAlerts(phone.PushServiceUrl+"/", func(string, string) bool { return mobile })
	alerts.firstSeen = now
	if !alerts.NextCheck().Equal(now.Add(verificationGrace)) {
		t.Fatal("desktop presence must not delay the alert until the fallback")
	}
	check := func(want bool) {
		t.Helper()
		if alerts.ready(phone, "room") != want {
			t.Fatalf("ready = %t, want %t", !want, want)
		}
	}
	check(false)
	desktop = false
	check(true)
	desktop = true
	now = now.Add(verificationGrace)
	if !alerts.NextCheck().IsZero() {
		t.Fatal("expired grace kept listener awake")
	}
	check(true)
	mobile = true
	check(false)
	phone.PushWhenActive = true
	check(true)
	phone.PushDecisions = false
	check(false)
	phone.PushDecisions = true
	phone.PushServiceUrl = "https://old-relay"
	check(false)
}

type verificationTransport func(*http.Request) (*http.Response, error)

func (f verificationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVerificationDelivery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status []int
		err    error
		retry  bool
	}{
		{"current Relay", []int{204}, nil, false},
		{"older Relay", []int{400, 204}, nil, false},
		{"explicit rejection", []int{503}, nil, true},
		{"provider receipt lost", []int{502}, nil, false},
		{"proxy timeout", []int{504}, nil, false},
		{"older Relay receipt lost", []int{400, 502}, nil, false},
		{"older Relay unavailable", []int{400, 503}, nil, true},
		{"rate limited", []int{429}, nil, true},
		{"connection refused", nil, &net.OpError{Op: "dial", Err: errors.New("refused")}, true},
		{"unknown delivery", nil, io.ErrUnexpectedEOF, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(100, 0)
			phone := store.ListPushTargetsForRoomRow{ID: "phone", PushDecisions: true, PushWhenActive: true, PushServiceUrl: "https://relay"}
			var sent []string
			client := &http.Client{Transport: verificationTransport(func(r *http.Request) (*http.Response, error) {
				var request sendRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				if request.Handle.EventID != "verification_opaque" || request.Handle.RoomID != "room" || r.URL.Path != "/v1/push/send" {
					t.Fatal("wrong notification handle")
				}
				sent = append(sent, request.Kind)
				if tc.err != nil {
					return nil, tc.err
				}
				return &http.Response{StatusCode: tc.status[len(sent)-1], Body: io.NopCloser(strings.NewReader(""))}, nil
			})}
			w := &Worker{now: func() time.Time { return now }, client: client}
			alerts := w.VerificationAlerts(phone.PushServiceUrl, nil)
			alerts.attempts = make(map[string]verificationAttempt)
			alerts.eventID = "verification_opaque"
			err := alerts.notify(t.Context(), phone, "room", func() bool { return true })
			want := []string{KindVerification}
			if len(tc.status) == 2 {
				want = append(want, KindDecision)
			}
			wantError := tc.err != nil || tc.status[len(tc.status)-1] >= 300
			if !slices.Equal(sent, want) || (err != nil) != wantError {
				t.Fatalf("kinds %v, error %v", sent, err)
			}
			if alerts.ready(phone, "room") {
				t.Fatal("retried immediately")
			}
			now = now.Add(verificationGrace)
			if alerts.ready(phone, "room") != tc.retry {
				t.Fatal("incorrect retry after delay")
			}
			if tc.retry {
				alerts.retry(phone.ID)
				now = now.Add(verificationGrace)
				if alerts.ready(phone, "room") {
					t.Fatal("repeated failures did not back off")
				}
			}
		})
	}
}

func TestVerificationResealsPreviewOnLegacyRelayDowngrade(t *testing.T) {
	hostPriv, _ := hex.DecodeString("101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f")
	pushPriv, _ := hex.DecodeString("404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f")
	hostPub, _ := curve25519.X25519(hostPriv, curve25519.Basepoint)
	pushPub, _ := curve25519.X25519(pushPriv, curve25519.Basepoint)
	hostHash := sha256.Sum256(hostPub)
	hostID := hex.EncodeToString(hostHash[:16])

	var requests []sendRequest
	client := &http.Client{Transport: verificationTransport(func(r *http.Request) (*http.Response, error) {
		var req sendRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, req)
		status := http.StatusBadRequest
		if len(requests) == 2 {
			status = http.StatusAccepted
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	w := &Worker{
		hostID:   hostID,
		now:      time.Now,
		client:   client,
		staticDH: func(peer []byte) ([]byte, error) { return curve25519.X25519(hostPriv, peer) },
	}
	alerts := w.VerificationAlerts("https://relay", nil)
	alerts.attempts = make(map[string]verificationAttempt)
	alerts.eventID = "verification_42"
	preview := BuildVerificationPreview("Dev Team", "Architect", false, "https://github.com/login", "Chrome", "en")
	phone := store.ListPushTargetsForRoomRow{
		ID: "phone_1", PushDecisions: true, PushWhenActive: true,
		PushServiceUrl: "https://relay", PushPublicKey: pushPub, PushLanguage: "en",
	}
	if err := alerts.notifyWithPreview(t.Context(), phone, "room_1", &preview, func() bool { return true }); err != nil {
		t.Fatalf("notifyWithPreview: %v", err)
	}
	if len(requests) != 2 || requests[0].Kind != KindVerification || requests[1].Kind != KindDecision {
		t.Fatalf("unexpected requests: %+v", requests)
	}
	gotFirst := openPreviewForTest(t, requests[0].Ciphertext, pushPriv, hostPub, requests[0].Handle, KindVerification)
	gotSecond := openPreviewForTest(t, requests[1].Ciphertext, pushPriv, hostPub, requests[1].Handle, KindDecision)
	if gotFirst != preview || gotSecond != preview {
		t.Fatalf("decrypted mismatch: %+v / %+v vs %+v", gotFirst, gotSecond, preview)
	}
}
