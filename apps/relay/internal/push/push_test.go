package push

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	token = "ExponentPushToken[abcdefghijklmnop]"
	host  = "0123456789abcdef0123456789abcdef"
)

type fakeExpo struct {
	mu       sync.Mutex
	requests []map[string]any
	auth     string
	reply    string
}

func (e *fakeExpo) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.requests)
}

func newServiceWithIP(t *testing.T, now *time.Time, clientAddress func(*http.Request) string) (*Service, *fakeExpo, *httptest.Server) {
	t.Helper()
	expo := &fakeExpo{reply: `{"data":[{"status":"ok","id":"r1"}]}`}
	expoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		expo.mu.Lock()
		expo.auth = r.Header.Get("Authorization")
		expo.requests = append(expo.requests, body...)
		reply := expo.reply
		expo.mu.Unlock()
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(expoServer.Close)
	service, err := New(Options{
		SealKey: bytes.Repeat([]byte{7}, 32), ExpoAccessToken: "expo-secret", ExpoURL: expoServer.URL,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		ClientAddress: clientAddress,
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

func newService(t *testing.T, now *time.Time) (*Service, *fakeExpo, *httptest.Server) {
	t.Helper()
	return newServiceWithIP(t, now, func(*http.Request) string { return "198.51.100.1" })
}

func postWithHeaders(t *testing.T, server *httptest.Server, path string, body any, headers map[string]string) (int, http.Header, map[string]any) {
	t.Helper()
	encoded, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(response.Body).Decode(&out)
	return response.StatusCode, response.Header, out
}

func post(t *testing.T, server *httptest.Server, path string, body any) (int, map[string]any) {
	t.Helper()
	status, _, out := postWithHeaders(t, server, path, body, nil)
	return status, out
}

func grantFor(t *testing.T, server *httptest.Server) string {
	t.Helper()
	status, body := post(t, server, "/v1/push/grants", map[string]string{"expo_token": token, "host_id": host})
	if status != 200 {
		t.Fatalf("grant status %d %v", status, body)
	}
	return body["grant"].(string)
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
	// A Room's next alert replaces this one and groups with it.
	if r := expo.requests[0]; r["collapseId"] != "message:room_1" || r["tag"] != "message:room_1" ||
		r["threadId"] != "room_1" || r["interruptionLevel"] != "active" {
		t.Fatalf("alert grouping %v", r)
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

func grantForTokenFromIP(t *testing.T, server *httptest.Server, expoToken, ip string) string {
	t.Helper()
	status, _, body := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
		"expo_token": expoToken,
		"host_id":    host,
	}, map[string]string{"X-Test-IP": ip})
	if status != http.StatusOK {
		t.Fatalf("grant status %d %v", status, body)
	}
	return body["grant"].(string)
}

func sendFromIP(t *testing.T, server *httptest.Server, grant, ip string) (int, http.Header, map[string]any) {
	t.Helper()
	return postWithHeaders(t, server, "/v1/push/send", map[string]any{
		"grant":  grant,
		"kind":   "message",
		"handle": map[string]string{"host_id": host, "room_id": "room_1", "event_id": "event_1"},
	}, map[string]string{"X-Test-IP": ip})
}

func assertRetryAfter(t *testing.T, headers http.Header, wantMin, wantMax int) {
	t.Helper()
	raw := headers.Get("Retry-After")
	seconds, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("Retry-After = %q, want integer seconds: %v", raw, err)
	}
	if seconds < wantMin || seconds > wantMax {
		t.Fatalf("Retry-After = %d, want in [%d, %d]", seconds, wantMin, wantMax)
	}
}

func TestSendPerIPRateLimitBlocksDistinctTokenAmplification(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 15, 0, time.UTC)
	_, expo, server := newServiceWithIP(t, &now, func(r *http.Request) string {
		return r.Header.Get("X-Test-IP")
	})

	// Mint 4 distinct fake-token grants; none will hit PerDevicePerMinute (30)
	// before SendsPerIPPerMinute (60) triggers.
	grants := make([]string, 4)
	for i := range grants {
		tok := fmt.Sprintf("ExponentPushToken[fake_token_%04d]", i)
		grants[i] = grantForTokenFromIP(t, server, tok, "198.51.100.10")
	}

	for i := range SendsPerIPPerMinute {
		status, _, _ := sendFromIP(t, server, grants[i%len(grants)], "198.51.100.10")
		if status != http.StatusAccepted {
			t.Fatalf("send %d status %d, want 202", i, status)
		}
	}

	// Next send from the same IP with another distinct token must be blocked
	// before reaching Expo.
	extraGrant := grantForTokenFromIP(t, server, "ExponentPushToken[fake_token_extra]", "198.51.100.10")
	status, headers, body := sendFromIP(t, server, extraGrant, "198.51.100.10")
	if status != http.StatusTooManyRequests {
		t.Fatalf("over per-IP send limit = %d, want 429", status)
	}
	if errObj, _ := body["error"].(map[string]any); errObj["code"] != "RATE_LIMITED" {
		t.Fatalf("unexpected error body: %v", body)
	}
	assertRetryAfter(t, headers, 45, 45)
	if got := expo.count(); got != SendsPerIPPerMinute {
		t.Fatalf("expo received %d requests, want %d", got, SendsPerIPPerMinute)
	}

	// Another IP is unaffected in the same minute.
	status, _, _ = sendFromIP(t, server, extraGrant, "198.51.100.11")
	if status != http.StatusAccepted {
		t.Fatalf("other IP send status = %d, want 202", status)
	}

	// Advancing to the next minute restores the original IP's quota.
	now = now.Add(time.Minute)
	status, _, _ = sendFromIP(t, server, extraGrant, "198.51.100.10")
	if status != http.StatusAccepted {
		t.Fatalf("next minute send status = %d, want 202", status)
	}
}

func TestSendGlobalRateLimitAcrossDistinctIPsAndTokens(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 20, 0, time.UTC)
	svc, expo, server := newServiceWithIP(t, &now, func(r *http.Request) string {
		return r.Header.Get("X-Test-IP")
	})
	if svc.sendGlobal.perMinute != GlobalSendsPerMinute {
		t.Fatalf("default sendGlobal = %d, want %d", svc.sendGlobal.perMinute, GlobalSendsPerMinute)
	}
	svc.sendGlobal = newMinuteCounter(5)
	svc.sendByIP = newKeyedLimiter(2, 0, MaxTrackedKeys)

	// Invalid grants must not consume the global send quota.
	for i := range 10 {
		ip := fmt.Sprintf("203.0.113.%d", i+1)
		status, _, _ := sendFromIP(t, server, "invalid-grant", ip)
		if status != http.StatusUnauthorized {
			t.Fatalf("invalid grant %d = %d, want 401", i, status)
		}
	}

	// A single abusive IP hitting its per-IP limit must not consume global quota.
	abuserGrant := grantForTokenFromIP(t, server, "ExponentPushToken[abuser_tok_001]", "198.51.100.1")
	for i := range 2 {
		if status, _, _ := sendFromIP(t, server, abuserGrant, "198.51.100.1"); status != http.StatusAccepted {
			t.Fatalf("abuser send %d = %d, want 202", i, status)
		}
	}
	for i := range 5 {
		if status, _, _ := sendFromIP(t, server, abuserGrant, "198.51.100.1"); status != http.StatusTooManyRequests {
			t.Fatalf("abuser blocked send %d = %d, want 429", i, status)
		}
	}

	// Remaining 3 global slots succeed from distinct IPs and distinct tokens.
	for i := range 3 {
		ip := fmt.Sprintf("198.51.100.%d", i+2)
		grant := grantForTokenFromIP(t, server, fmt.Sprintf("ExponentPushToken[dist_tok_%04d]", i), ip)
		if status, _, _ := sendFromIP(t, server, grant, ip); status != http.StatusAccepted {
			t.Fatalf("distinct send %d = %d, want 202", i, status)
		}
	}

	// 6th valid send from a brand-new IP and brand-new token hits the global cap.
	blockedGrant := grantForTokenFromIP(t, server, "ExponentPushToken[dist_tok_blocked]", "198.51.100.99")
	status, headers, _ := sendFromIP(t, server, blockedGrant, "198.51.100.99")
	if status != http.StatusTooManyRequests {
		t.Fatalf("over global send limit = %d, want 429", status)
	}
	assertRetryAfter(t, headers, 40, 40)
	if got := expo.count(); got != 5 {
		t.Fatalf("expo received %d requests, want 5", got)
	}

	// Next minute restores global sends.
	now = now.Add(time.Minute)
	if status, _, _ := sendFromIP(t, server, blockedGrant, "198.51.100.99"); status != http.StatusAccepted {
		t.Fatalf("next minute send = %d, want 202", status)
	}
}

func TestGrantPerIPAndGlobalRateLimits(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 30, 0, time.UTC)
	svc, _, server := newServiceWithIP(t, &now, func(r *http.Request) string {
		return r.Header.Get("X-Test-IP")
	})
	if svc.grantByIP.perMinute != GrantsPerMinute || svc.grantGlobal.perMinute != GlobalGrantsPerMinute {
		t.Fatalf("unexpected default grant limits: ip=%d global=%d", svc.grantByIP.perMinute, svc.grantGlobal.perMinute)
	}

	// Per-IP grant limit blocks the 21st request from one IP while another IP works.
	for i := range GrantsPerMinute {
		status, _, _ := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
			"expo_token": fmt.Sprintf("ExponentPushToken[ip_grant_%04d]", i),
			"host_id":    host,
		}, map[string]string{"X-Test-IP": "198.51.100.20"})
		if status != http.StatusOK {
			t.Fatalf("grant %d status %d, want 200", i, status)
		}
	}
	status, headers, _ := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
		"expo_token": "ExponentPushToken[ip_grant_over]",
		"host_id":    host,
	}, map[string]string{"X-Test-IP": "198.51.100.20"})
	if status != http.StatusTooManyRequests {
		t.Fatalf("over per-IP grant limit = %d, want 429", status)
	}
	assertRetryAfter(t, headers, 30, 30)

	// Configure a small global grant limit to test cross-IP enforcement.
	svc.grantGlobal = newMinuteCounter(3)

	// Malformed grant requests do not consume the global grant quota.
	for i := range 5 {
		status, _, _ := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
			"expo_token": "not-valid",
			"host_id":    host,
		}, map[string]string{"X-Test-IP": fmt.Sprintf("203.0.113.%d", i+1)})
		if status != http.StatusBadRequest {
			t.Fatalf("invalid grant %d = %d, want 400", i, status)
		}
	}

	for i := range 3 {
		status, _, _ := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
			"expo_token": fmt.Sprintf("ExponentPushToken[global_grant_%04d]", i),
			"host_id":    host,
		}, map[string]string{"X-Test-IP": fmt.Sprintf("198.51.100.%d", 30+i)})
		if status != http.StatusOK {
			t.Fatalf("global grant %d = %d, want 200", i, status)
		}
	}
	status, headers, _ = postWithHeaders(t, server, "/v1/push/grants", map[string]string{
		"expo_token": "ExponentPushToken[global_grant_over]",
		"host_id":    host,
	}, map[string]string{"X-Test-IP": "198.51.100.99"})
	if status != http.StatusTooManyRequests {
		t.Fatalf("over global grant limit = %d, want 429", status)
	}
	assertRetryAfter(t, headers, 30, 30)

	// Next minute restores both per-IP and global grant quotas.
	now = now.Add(time.Minute)
	status, _, _ = postWithHeaders(t, server, "/v1/push/grants", map[string]string{
		"expo_token": "ExponentPushToken[next_minute_grant]",
		"host_id":    host,
	}, map[string]string{"X-Test-IP": "198.51.100.20"})
	if status != http.StatusOK {
		t.Fatalf("next minute grant = %d, want 200", status)
	}
}

func TestPerDeviceDailyQuotaAndRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	svc, _, server := newService(t, &now)
	svc.sendByDevice = newKeyedLimiter(2, 3, MaxTrackedKeys)
	grant := grantFor(t, server)

	if status, _ := send(t, server, grant, "decision", host); status != http.StatusAccepted {
		t.Fatalf("send 1 = %d", status)
	}
	if status, _ := send(t, server, grant, "decision", host); status != http.StatusAccepted {
		t.Fatalf("send 2 = %d", status)
	}
	// Advance to next minute so only the daily limit applies on the 4th send.
	now = now.Add(time.Minute)
	if status, _ := send(t, server, grant, "decision", host); status != http.StatusAccepted {
		t.Fatalf("send 3 = %d", status)
	}
	status, headers, _ := postWithHeaders(t, server, "/v1/push/send", map[string]any{
		"grant":  grant,
		"kind":   "decision",
		"handle": map[string]string{"host_id": host, "room_id": "room_1", "event_id": "event_1"},
	}, nil)
	if status != http.StatusTooManyRequests {
		t.Fatalf("over daily limit = %d, want 429", status)
	}
	wantSeconds := int((14*time.Hour - time.Minute).Seconds())
	assertRetryAfter(t, headers, wantSeconds, wantSeconds)

	// Next UTC day resets the daily quota.
	now = time.Date(2026, 11, 23, 0, 0, 1, 0, time.UTC)
	if status, _ := send(t, server, grant, "decision", host); status != http.StatusAccepted {
		t.Fatalf("next day send = %d, want 202", status)
	}
}

func TestKeyedLimiterBoundedCapacityAndAmortizedEviction(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	limiter := newKeyedLimiter(2, 0, MaxTrackedKeys)

	// Insert 25,000 unique keys in one minute: map size must never exceed MaxTrackedKeys
	// and each call must stay O(1).
	started := time.Now()
	const totalKeys = 25000
	for i := range totalKeys {
		ok, _ := limiter.allow(fmt.Sprintf("ip-%d", i), now)
		if !ok {
			t.Fatalf("fresh key %d unexpectedly denied", i)
		}
		if n := limiter.len(); n > MaxTrackedKeys {
			t.Fatalf("entries = %d, exceeds cap %d", n, MaxTrackedKeys)
		}
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("%d unique keys took %v, expected O(1) per call", totalKeys, elapsed)
	}
	if got := limiter.len(); got != MaxTrackedKeys {
		t.Fatalf("entries = %d, want %d at cap", got, MaxTrackedKeys)
	}

	// Minute-only entries expire after 1 minute (not 24 hours) and drain via
	// amortized tail sweeps.
	now = now.Add(time.Minute)
	for i := range (MaxTrackedKeys / evictBatch) + 2 {
		if ok, _ := limiter.allow("steady-key", now); i < 2 && !ok {
			t.Fatalf("steady key call %d denied", i)
		}
	}
	if got := limiter.len(); got != 1 {
		t.Fatalf("after minute rollover sweep, entries = %d, want 1", got)
	}

	// Day-tracked entries stay across minutes on the same UTC day and expire
	// once the UTC day rolls over.
	dayLimiter := newKeyedLimiter(2, 5, 64)
	dayNow := time.Date(2026, 11, 22, 23, 58, 0, 0, time.UTC)
	for i := range 20 {
		if ok, _ := dayLimiter.allow(fmt.Sprintf("dev-%d", i), dayNow); !ok {
			t.Fatalf("device %d denied", i)
		}
	}
	dayNow = dayNow.Add(time.Minute)
	if ok, _ := dayLimiter.allow("dev-fresh", dayNow); !ok {
		t.Fatal("fresh device denied")
	}
	if got := dayLimiter.len(); got != 21 {
		t.Fatalf("same-day entries = %d, want 21", got)
	}
	dayNow = time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	for range 5 {
		dayLimiter.allow("dev-next-day", dayNow)
	}
	if got := dayLimiter.len(); got != 1 {
		t.Fatalf("after day rollover sweep, entries = %d, want 1", got)
	}
}

func TestKeyedLimiterHotAbuserPinnedAtHeadDuringChurn(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	limiter := newKeyedLimiter(2, 0, 64)

	// Abuser exhausts its limit.
	for range 2 {
		if ok, _ := limiter.allow("abuser", now); !ok {
			t.Fatal("initial abuser request denied")
		}
	}
	// Churn 200 distinct keys while abuser keeps hammering; abuser stays pinned
	// near MRU head and remains blocked.
	for i := range 200 {
		if ok, _ := limiter.allow(fmt.Sprintf("churn-%d", i), now); !ok {
			t.Fatalf("churn key %d denied", i)
		}
		if i%10 == 0 {
			if ok, _ := limiter.allow("abuser", now); ok {
				t.Fatalf("abuser bypassed rate limit during churn at step %d", i)
			}
		}
	}
	if got := limiter.len(); got > 64 {
		t.Fatalf("entries = %d, exceeds cap 64", got)
	}
}

func TestDefaultClientAddressIgnoresUntrustedForwardedFor(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	_, _, server := newServiceWithIP(t, &now, nil)

	// Spoofing X-Forwarded-For with a different IP on every request must not
	// bypass the default RemoteAddr-based per-IP grant limit.
	for i := range GrantsPerMinute {
		status, _, _ := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
			"expo_token": fmt.Sprintf("ExponentPushToken[spoof_%04d]", i),
			"host_id":    host,
		}, map[string]string{"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i+1)})
		if status != http.StatusOK {
			t.Fatalf("grant %d status %d, want 200", i, status)
		}
	}
	status, _, _ := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
		"expo_token": "ExponentPushToken[spoof_over]",
		"host_id":    host,
	}, map[string]string{"X-Forwarded-For": "203.0.113.250"})
	if status != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Forwarded-For bypassed grant limit: status = %d, want 429", status)
	}
}

func TestConcurrentGrantsAndSendsRaceFreeAndBounded(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	svc, _, server := newServiceWithIP(t, &now, func(r *http.Request) string {
		return r.Header.Get("X-Test-IP")
	})
	svc.grantByIP = newKeyedLimiter(GrantsPerMinute, 0, 32)
	svc.sendByIP = newKeyedLimiter(SendsPerIPPerMinute, 0, 32)
	svc.sendByDevice = newKeyedLimiter(PerDevicePerMinute, PerDevicePerDay, 32)

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 10 {
				ip := fmt.Sprintf("198.51.%d.%d", id, i)
				tok := fmt.Sprintf("ExponentPushToken[race_%02d_%02d]", id, i)
				status, _, body := postWithHeaders(t, server, "/v1/push/grants", map[string]string{
					"expo_token": tok,
					"host_id":    host,
				}, map[string]string{"X-Test-IP": ip})
				if status == http.StatusOK {
					sendFromIP(t, server, body["grant"].(string), ip)
				}
			}
		}(g)
	}
	wg.Wait()

	if svc.grantByIP.len() > 32 || svc.sendByIP.len() > 32 || svc.sendByDevice.len() > 32 {
		t.Fatalf("tables exceeded cap 32: grantByIP=%d sendByIP=%d sendByDevice=%d",
			svc.grantByIP.len(), svc.sendByIP.len(), svc.sendByDevice.len())
	}
}
