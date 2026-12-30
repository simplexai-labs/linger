package push

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	token = "ExponentPushToken[abcdefghijklmnop]"
	host  = "0123456789abcdef0123456789abcdef"
)

type fakeExpo struct {
	requests []map[string]any
	auth     string
	reply    string
}

func newService(t *testing.T, now *time.Time) (*Service, *fakeExpo, *httptest.Server) {
	t.Helper()
	expo := &fakeExpo{reply: `{"data":[{"status":"ok","id":"r1"}]}`}
	expoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expo.auth = r.Header.Get("Authorization")
		var body []map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		expo.requests = append(expo.requests, body...)
		_, _ = io.WriteString(w, expo.reply)
	}))
	t.Cleanup(expoServer.Close)
	service, err := New(Options{
		SealKey: bytes.Repeat([]byte{7}, 32), ExpoAccessToken: "expo-secret", ExpoURL: expoServer.URL,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		ClientAddress: func(*http.Request) string { return "198.51.100.1" },
		Now:           func() time.Time { return *now },
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	service.Register(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return service, expo, server
}

func requestJSON(t *testing.T, method string, server *httptest.Server, path string, body any) (int, map[string]any) {
	t.Helper()
	encoded, _ := json.Marshal(body)
	req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(response.Body).Decode(&out)
	return response.StatusCode, out
}

func post(t *testing.T, server *httptest.Server, path string, body any) (int, map[string]any) {
	t.Helper()
	return requestJSON(t, http.MethodPost, server, path, body)
}

func put(t *testing.T, server *httptest.Server, path string, body any) (int, map[string]any) {
	t.Helper()
	return requestJSON(t, http.MethodPut, server, path, body)
}

func grantForTokenHost(t *testing.T, server *httptest.Server, expoTok, hostID string) string {
	t.Helper()
	status, body := post(t, server, "/v1/push/grants", map[string]string{"expo_token": expoTok, "host_id": hostID})
	if status != 200 {
		t.Fatalf("grant status %d %v", status, body)
	}
	return body["grant"].(string)
}

func grantFor(t *testing.T, server *httptest.Server) string {
	t.Helper()
	return grantForTokenHost(t, server, token, host)
}

func send(t *testing.T, server *httptest.Server, grant, kind, hostID string) (int, map[string]any) {
	t.Helper()
	return post(t, server, "/v1/push/send", map[string]any{
		"grant": grant, "kind": kind,
		"handle": map[string]string{"host_id": hostID, "room_id": "room_1", "event_id": "event_1"},
	})
}

func TestAGrantDeliversAGenericAlertForItsComputerOnly(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	_, expo, server := newService(t, &now)
	grant := grantFor(t, server)
	if strings.Contains(grant, "abcdefghijklmnop") {
		t.Fatal("the grant shows the Expo token")
	}
	if status, _ := send(t, server, grant, "message", host); status != http.StatusAccepted {
		t.Fatalf("send status %d", status)
	}
	if len(expo.requests) != 1 || expo.requests[0]["to"] != token || expo.requests[0]["body"] != "You have a new reply" || expo.auth != "Bearer expo-secret" {
		t.Fatalf("expo got %v auth %q", expo.requests, expo.auth)
	}
	// Message alerts group by Room (threadId) and keep distinct, APNs-safe
	// collapse keys so concurrent Agents in a group chat do not overwrite each
	// other.
	wantCollapseKey := pushCollapseKey("message", "room_1", "event_1")
	if r := expo.requests[0]; r["collapseId"] != wantCollapseKey || r["tag"] != wantCollapseKey ||
		r["threadId"] != "room_1" || r["interruptionLevel"] != "active" {
		t.Fatalf("alert grouping %v", r)
	}
	if _, hasMutable := expo.requests[0]["mutableContent"]; hasMutable {
		t.Fatalf("generic alert unexpectedly set mutableContent: %v", expo.requests[0])
	}
	data := expo.requests[0]["data"].(map[string]any)
	if data["room_id"] != "room_1" || data["host_id"] != host || data["kind"] != "message" {
		t.Fatalf("alert data %v", data)
	}
	if status, _ := send(t, server, grant, "message", strings.Repeat("f", 32)); status != http.StatusUnauthorized {
		t.Fatalf("another computer's send = %d", status)
	}
	if status, _ := send(t, server, grant+"x", "message", host); status != http.StatusUnauthorized {
		t.Fatalf("tampered grant = %d", status)
	}
	if status, _ := send(t, server, grant, "content", host); status != http.StatusBadRequest {
		t.Fatalf("unknown kind = %d", status)
	}
}

func TestVerificationAlertsKeepDecisionsAndPageDataSeparate(t *testing.T) {
	now := time.Now()
	_, expo, server := newService(t, &now)
	for _, tc := range []struct{ lang, title, want string }{
		{"zh-CN", "\u8bf7\u63a5\u7ba1\u7f51\u9875\u5b8c\u6210\u9a8c\u8bc1", "\u4efb\u52a1\u5df2\u6682\u505c\u3002\u70b9\u6309\u8fd4\u56de\u539f\u804a\u5929\u3002"},
		{"en", "Take over the web page to verify", "Your task is paused. Tap to return to the chat."},
		{"", "Take over the web page to verify", "Your task is paused. Tap to return to the chat."},
	} {
		status, body := post(t, server, "/v1/push/grants", map[string]string{"expo_token": token, "host_id": host, "language": tc.lang})
		if status != 200 {
			t.Fatalf("grant status %d", status)
		}
		status, _ = post(t, server, "/v1/push/send", map[string]any{
			"grant": body["grant"], "kind": "verification",
			"handle": map[string]string{"host_id": host, "room_id": "room_1", "event_id": "verification_123", "origin": "private.example"},
		})
		if status != http.StatusAccepted {
			t.Fatalf("send status %d", status)
		}
		msg := expo.requests[len(expo.requests)-1]
		data := msg["data"].(map[string]any)
		if msg["title"] != tc.title || msg["body"] != tc.want || msg["collapseId"] != "verification:room_1" || msg["tag"] != msg["collapseId"] ||
			msg["ttl"] != (12*time.Hour).Seconds() || msg["interruptionLevel"] != "time-sensitive" ||
			len(data) != 4 || data["kind"] != "verification" || data["event_id"] != "verification_123" || data["room_id"] != "room_1" || data["host_id"] != host {
			t.Fatalf("unexpected verification alert: %v", msg)
		}
	}
}

func TestAlertsFollowTheGrantsLanguage(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	_, expo, server := newService(t, &now)
	for _, c := range []struct{ language, body string }{
		{"zh-CN", "Linger \u9700\u8981\u4f60\u505a\u51b3\u5b9a"},
		{"tlh", "Linger needs your decision"},
		{"", "Linger needs your decision"},
	} {
		status, body := post(t, server, "/v1/push/grants", map[string]string{"expo_token": token, "host_id": host, "language": c.language})
		if status != 200 {
			t.Fatalf("grant status %d %v", status, body)
		}
		if status, _ := send(t, server, body["grant"].(string), "decision", host); status != http.StatusAccepted {
			t.Fatalf("send status %d", status)
		}
		if got := expo.requests[len(expo.requests)-1]; got["body"] != c.body || got["title"] != "Linger" {
			t.Fatalf("language %q: alert %v", c.language, got)
		}
	}
}

func TestGrantsExpireAndQuotasHold(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	_, _, server := newService(t, &now)
	grant := grantFor(t, server)
	for i := range PerDevicePerMinute {
		if status, _ := send(t, server, grant, "decision", host); status != http.StatusAccepted {
			t.Fatalf("send %d status %d", i, status)
		}
	}
	if status, _ := send(t, server, grant, "decision", host); status != http.StatusTooManyRequests {
		t.Fatalf("over the minute quota = %d", status)
	}
	now = now.Add(GrantLifetime + time.Minute)
	if status, _ := send(t, server, grant, "decision", host); status != http.StatusGone {
		t.Fatalf("expired grant = %d", status)
	}
}

func TestGrantsForOneDeviceShareItsQuota(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	_, _, server := newService(t, &now)
	first := grantFor(t, server)
	now = now.Add(time.Second)
	second := grantFor(t, server)
	if first == second {
		t.Fatal("grants should differ")
	}
	for i := range PerDevicePerMinute {
		if status, _ := send(t, server, first, "decision", host); status != http.StatusAccepted {
			t.Fatalf("send %d status %d", i, status)
		}
	}
	if status, _ := send(t, server, second, "decision", host); status != http.StatusTooManyRequests {
		t.Fatalf("a second grant for the same device = %d", status)
	}
}

func TestAnUnregisteredDeviceIsReportedGone(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	_, expo, server := newService(t, &now)
	grant := grantFor(t, server)
	expo.reply = `{"data":[{"status":"error","details":{"error":"DeviceNotRegistered"}}]}`
	if status, _ := send(t, server, grant, "message", host); status != http.StatusGone {
		t.Fatalf("unregistered device = %d", status)
	}
}

func TestGrantRequestsAreValidated(t *testing.T) {
	now := time.Now()
	_, _, server := newService(t, &now)
	for _, body := range []map[string]string{
		{"expo_token": "not-a-token", "host_id": host},
		{"expo_token": token, "host_id": "short"},
	} {
		if status, _ := post(t, server, "/v1/push/grants", body); status != http.StatusBadRequest {
			t.Fatalf("%v = %d", body, status)
		}
	}
}

func TestVerificationReceipt(t *testing.T) {
	now := time.Now()
	_, expo, server := newService(t, &now)
	grant := grantFor(t, server)
	for _, tc := range []struct {
		reply string
		want  int
	}{
		{`{"data":[{"status":"error","details":{"error":"MessageRateExceeded"}}]}`, http.StatusServiceUnavailable},
		{`{"data":[{"status":"error","details":{"error":"DeviceNotRegistered"}}]}`, http.StatusGone},
		{`{"data":[{}]}`, http.StatusBadGateway},
		{`{"data":[`, http.StatusBadGateway},
	} {
		expo.reply = tc.reply
		if got, _ := send(t, server, grant, "verification", host); got != tc.want {
			t.Fatalf("receipt %q: got %d, want %d", tc.reply, got, tc.want)
		}
	}
}

func TestEncryptedPreviewCiphertextPassthroughAndValidation(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	_, expo, server := newService(t, &now)
	grant := grantFor(t, server)
	validCT := "ASO3u4yRrgCHEfsShGeAvN8eBl-CG9_sSfV-fH3NTEgjmwb2YPkkPwogeFSC4UHbu4zHNw3m5oI7khll4vxFvYvx5-tsZvz0d9MPjKmCAYkUITtEAjf-7cjgEEelureCHy8PBeNWa7WSbNBNp3dL3UwhrE30uKwUcrDKyNd9M-g7mTiPPg9q7VDjmg8"

	// Two messages in the same Room get distinct, APNs-safe (<= 64-byte)
	// collapseId/tag values while sharing threadId and carrying mutableContent
	// + opaque data.ct, even for real 37-byte room_* and 48-byte milestone IDs.
	roomID := "room_0123456789abcdef0123456789abcdef"
	eventIDs := []string{
		"event_0123456789abcdef0123456789abcdef",
		"meeting_summary_0123456789abcdef0123456789abcdef",
	}
	for _, eventID := range eventIDs {
		status, _ := post(t, server, "/v1/push/send", map[string]any{
			"grant":      grant,
			"kind":       "message",
			"handle":     map[string]string{"host_id": host, "room_id": roomID, "event_id": eventID},
			"ciphertext": validCT,
		})
		if status != http.StatusAccepted {
			t.Fatalf("send %s status %d", eventID, status)
		}
	}
	if len(expo.requests) != 2 {
		t.Fatalf("expo got %d requests, want 2", len(expo.requests))
	}
	seenKeys := map[string]bool{}
	for i, eventID := range eventIDs {
		msg := expo.requests[i]
		wantKey := pushCollapseKey("message", roomID, eventID)
		if len(wantKey) > maxAPNSCollapseIDBytes {
			t.Fatalf("msg %d collapseId length %d exceeds APNs 64-byte limit: %q", i, len(wantKey), wantKey)
		}
		if msg["collapseId"] != wantKey || msg["tag"] != wantKey || msg["threadId"] != roomID {
			t.Fatalf("msg %d grouping = %v", i, msg)
		}
		seenKeys[wantKey] = true
		if msg["mutableContent"] != true {
			t.Fatalf("msg %d mutableContent = %v, want true", i, msg["mutableContent"])
		}
		if msg["title"] != "Linger" || msg["body"] != "You have a new reply" {
			t.Fatalf("msg %d fallback alert changed: %v", i, msg)
		}
		data := msg["data"].(map[string]any)
		if len(data) != 5 || data["ct"] != validCT || data["host_id"] != host ||
			data["room_id"] != roomID || data["event_id"] != eventID || data["kind"] != "message" {
			t.Fatalf("msg %d data = %v", i, data)
		}
	}
	if len(seenKeys) != 2 {
		t.Fatalf("expected distinct collapseId values per event, got %v", seenKeys)
	}

	// Verification with ciphertext preserves per-room collapseId and TTL.
	status, _ := post(t, server, "/v1/push/send", map[string]any{
		"grant":      grant,
		"kind":       "verification",
		"handle":     map[string]string{"host_id": host, "room_id": "room_1", "event_id": "verification_9"},
		"ciphertext": validCT,
	})
	if status != http.StatusAccepted {
		t.Fatalf("verification send status %d", status)
	}
	vMsg := expo.requests[2]
	if vMsg["collapseId"] != "verification:room_1" || vMsg["mutableContent"] != true ||
		vMsg["data"].(map[string]any)["ct"] != validCT {
		t.Fatalf("verification msg = %v", vMsg)
	}

	// Malformed ciphertexts are rejected before contacting Expo.
	before := len(expo.requests)
	for _, bad := range []string{
		"short",
		strings.Repeat("a", 67),
		strings.Repeat("a", 1801),
		strings.Repeat("a", 68) + "+",
		strings.Repeat("a", 68) + "=",
		strings.Repeat("a", 68) + " ",
	} {
		status, _ := post(t, server, "/v1/push/send", map[string]any{
			"grant":      grant,
			"kind":       "message",
			"handle":     map[string]string{"host_id": host, "room_id": "room_1", "event_id": "event_bad"},
			"ciphertext": bad,
		})
		if status != http.StatusBadRequest {
			t.Fatalf("bad ciphertext len=%d status=%d, want 400", len(bad), status)
		}
	}
	if len(expo.requests) != before {
		t.Fatalf("invalid ciphertexts reached expo: %d -> %d", before, len(expo.requests))
	}
}

func errorCode(body map[string]any) string {
	errObj, _ := body["error"].(map[string]any)
	code, _ := errObj["code"].(string)
	return code
}

func TestSingleActiveHostPerDeviceSupersedesPreviousHost(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	_, expo, server := newService(t, &now)
	otherHost := "fedcba9876543210fedcba9876543210"
	otherToken := "ExponentPushToken[zzzzzzzzzzzzzzzz]"

	grantA := grantForTokenHost(t, server, token, host)
	grantOtherPhoneA := grantForTokenHost(t, server, otherToken, host)
	if status, _ := send(t, server, grantA, "message", host); status != http.StatusAccepted {
		t.Fatalf("initial hostA send = %d, want 202", status)
	}

	// Switching the phone to otherHost issues a new grant and supersedes host.
	grantB := grantForTokenHost(t, server, token, otherHost)
	beforeRejected := len(expo.requests)
	for range 3 {
		status, body := send(t, server, grantA, "message", host)
		if status != http.StatusGone || errorCode(body) != "GRANT_SUPERSEDED" {
			t.Fatalf("superseded hostA send = %d %v, want 410 GRANT_SUPERSEDED", status, body)
		}
	}
	if len(expo.requests) != beforeRejected {
		t.Fatalf("superseded sends reached expo: %d -> %d", beforeRejected, len(expo.requests))
	}

	// Another phone paired to hostA is unaffected.
	if status, _ := send(t, server, grantOtherPhoneA, "message", host); status != http.StatusAccepted {
		t.Fatalf("other phone on hostA send = %d, want 202", status)
	}

	// Rejected sends from hostA must not consume the device's per-minute quota
	// for the newly active hostB (1 send already happened on hostA earlier).
	for i := range PerDevicePerMinute - 1 {
		if status, _ := send(t, server, grantB, "decision", otherHost); status != http.StatusAccepted {
			t.Fatalf("active hostB send %d = %d, want 202", i, status)
		}
	}
	if status, _ := send(t, server, grantB, "decision", otherHost); status != http.StatusTooManyRequests {
		t.Fatalf("hostB over quota = %d, want 429", status)
	}
	// Even when the device is at quota, a superseded host still gets 410 so it
	// drops its stale grant instead of retrying.
	if status, body := send(t, server, grantA, "decision", host); status != http.StatusGone || errorCode(body) != "GRANT_SUPERSEDED" {
		t.Fatalf("superseded hostA at quota = %d %v, want 410 GRANT_SUPERSEDED", status, body)
	}

	// Switching back to hostA re-enables hostA and supersedes hostB.
	now = now.Add(time.Minute)
	grantAReturn := grantForTokenHost(t, server, token, host)
	if status, _ := send(t, server, grantAReturn, "message", host); status != http.StatusAccepted {
		t.Fatalf("returned hostA send = %d, want 202", status)
	}
	if status, body := send(t, server, grantB, "message", otherHost); status != http.StatusGone || errorCode(body) != "GRANT_SUPERSEDED" {
		t.Fatalf("superseded hostB send = %d %v, want 410 GRANT_SUPERSEDED", status, body)
	}
}

func TestPutActiveHostSwitchesClearsAndValidates(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	_, expo, server := newService(t, &now)
	otherHost := "fedcba9876543210fedcba9876543210"

	grantA := grantForTokenHost(t, server, token, host)

	// Switch to offline otherHost via PUT /v1/push/active-host: hostA is
	// immediately rejected with 410 GRANT_SUPERSEDED without issuing a grant.
	if status, _ := put(t, server, "/v1/push/active-host", map[string]string{
		"expo_token": token,
		"host_id":    otherHost,
	}); status != http.StatusNoContent {
		t.Fatalf("put active-host switch = %d, want 204", status)
	}
	if status, body := send(t, server, grantA, "message", host); status != http.StatusGone || errorCode(body) != "GRANT_SUPERSEDED" {
		t.Fatalf("hostA after active-host switch = %d %v, want 410 GRANT_SUPERSEDED", status, body)
	}

	// Switch back to hostA via PUT /v1/push/active-host: existing unexpired
	// grantA works again.
	if status, _ := put(t, server, "/v1/push/active-host", map[string]string{
		"expo_token": token,
		"host_id":    host,
	}); status != http.StatusNoContent {
		t.Fatalf("put active-host restore = %d, want 204", status)
	}
	if status, _ := send(t, server, grantA, "message", host); status != http.StatusAccepted {
		t.Fatalf("hostA after active-host restore = %d, want 202", status)
	}

	// Malformed requests return 400 and must not clobber the active host.
	for _, bad := range []map[string]any{
		{"expo_token": "not-a-token", "host_id": host},
		{"expo_token": token},
		{"expo_token": token, "host_id": nil},
		{"expo_token": token, "host_id": "short"},
		{"expo_token": token, "host_id": strings.ToUpper(host)},
	} {
		if status, _ := put(t, server, "/v1/push/active-host", bad); status != http.StatusBadRequest {
			t.Fatalf("bad active-host payload %v = %d, want 400", bad, status)
		}
	}
	if status, _ := send(t, server, grantA, "message", host); status != http.StatusAccepted {
		t.Fatalf("hostA after invalid PUTs = %d, want 202", status)
	}

	// Empty host_id explicitly clears the active host (push disabled / last
	// computer unpaired offline): all hosts get 410 GRANT_SUPERSEDED.
	if status, _ := put(t, server, "/v1/push/active-host", map[string]string{
		"expo_token": token,
		"host_id":    "",
	}); status != http.StatusNoContent {
		t.Fatalf("put active-host clear = %d, want 204", status)
	}
	before := len(expo.requests)
	if status, body := send(t, server, grantA, "decision", host); status != http.StatusGone || errorCode(body) != "GRANT_SUPERSEDED" {
		t.Fatalf("hostA after active-host clear = %d %v, want 410 GRANT_SUPERSEDED", status, body)
	}
	if len(expo.requests) != before {
		t.Fatalf("cleared device still delivered to expo: %d -> %d", before, len(expo.requests))
	}
}

func TestPutActiveHostRateLimitAndColdStartCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	svc, _, server := newService(t, &now)

	// A valid grant sealed before a Relay restart (cold start with empty
	// activeHosts) must still be accepted.
	preRestartGrant, err := svc.seal(sealedGrant{
		Token:     token,
		HostID:    host,
		ExpiresAt: now.Add(GrantLifetime).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := send(t, server, preRestartGrant, "message", host); status != http.StatusAccepted {
		t.Fatalf("cold-start grant send = %d, want 202", status)
	}

	// Expired activeHosts entries are pruned and do not linger.
	if status, _ := put(t, server, "/v1/push/active-host", map[string]string{
		"expo_token": token,
		"host_id":    "",
	}); status != http.StatusNoContent {
		t.Fatalf("put clear = %d, want 204", status)
	}
	now = now.Add(GrantLifetime + time.Minute)
	freshGrant, err := svc.seal(sealedGrant{
		Token:     token,
		HostID:    host,
		ExpiresAt: now.Add(GrantLifetime).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := send(t, server, freshGrant, "message", host); status != http.StatusAccepted {
		t.Fatalf("send after stale activeHost entry expired = %d, want 202", status)
	}

	// PUT /v1/push/active-host enforces GrantsPerMinute per client address.
	now = now.Add(time.Minute)
	for i := range GrantsPerMinute {
		if status, _ := put(t, server, "/v1/push/active-host", map[string]string{
			"expo_token": token,
			"host_id":    host,
		}); status != http.StatusNoContent {
			t.Fatalf("active-host call %d = %d, want 204", i, status)
		}
	}
	if status, body := put(t, server, "/v1/push/active-host", map[string]string{
		"expo_token": token,
		"host_id":    host,
	}); status != http.StatusTooManyRequests || errorCode(body) != "RATE_LIMITED" {
		t.Fatalf("active-host over rate limit = %d %v, want 429 RATE_LIMITED", status, body)
	}
}
