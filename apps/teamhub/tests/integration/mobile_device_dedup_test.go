package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flynn/noise"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
)

func testMobileSettings(channel string) config.Config {
	settings := config.ForTest()
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	settings.Mobile = config.MobileConfig{
		StaticKeySecret: secret,
		LANAddress:      "127.0.0.1:0",
		PushServiceURL:  "https://push.example.com",
		Channel:         channel,
	}
	return settings
}

func fetchRawPairingCode(t *testing.T, env *testEnv, session *http.Client) (map[string]any, map[string]any) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, _, body := env.request(session, http.MethodPost, "/v0/me/phone-pairings", nil, "")
		if status != http.StatusCreated {
			t.Fatalf("POST /v0/me/phone-pairings = %d %s", status, body)
		}
		var response map[string]any
		decode(t, body, &response)
		uri, _ := response["pairing_uri"].(string)
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(uri, "linger://pair?d="))
		if err != nil {
			t.Fatalf("decode pairing_uri: %v", err)
		}
		var qr map[string]any
		decode(t, raw, &qr)
		lan, _ := qr["lan"].([]any)
		if len(lan) > 0 || time.Now().After(deadline) {
			if len(lan) == 0 {
				t.Fatalf("pairing code never advertised LAN endpoint: %v", qr)
			}
			return response, qr
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func pairingEndpoint(t *testing.T, qr map[string]any) (string, []byte, string) {
	t.Helper()
	lan, _ := qr["lan"].([]any)
	lanURL, _ := lan[0].(string)
	hostKeyEncoded, _ := qr["host_key"].(string)
	hostKey, err := base64.RawURLEncoding.DecodeString(hostKeyEncoded)
	if err != nil {
		t.Fatalf("decode host_key: %v", err)
	}
	invite, _ := qr["invite"].(string)
	return lanURL, hostKey, invite
}

func listPhonesResponse(t *testing.T, env *testEnv, session *http.Client) []struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Platform string `json:"platform"`
} {
	t.Helper()
	status, _, body := env.request(session, http.MethodGet, "/v0/me/phones", nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET /v0/me/phones = %d %s", status, body)
	}
	var payload struct {
		Items []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Status   string `json:"status"`
			Platform string `json:"platform"`
		} `json:"items"`
	}
	decode(t, body, &payload)
	return payload.Items
}

func assertSocketCloses(t *testing.T, phone *mobilePhone, label string) {
	t.Helper()
	_ = phone.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for i := 0; i < 4; i++ {
		if _, err := phone.next(); err != nil {
			return
		}
	}
	t.Fatalf("%s stayed open after expected disconnect", label)
}

func TestMobilePhoneSelfUnpairEndpoint(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newPersistentSessionEnvWithConfig(t, testMobileSettings(""))
	alice := env.login("alice", alicePassword)

	// Browsers cannot call DELETE /v0/me/phone.
	if status, _, body := env.request(alice, http.MethodDelete, "/v0/me/phone", nil, ""); status != http.StatusForbidden || !strings.Contains(string(body), "PHONE_ONLY") {
		t.Fatalf("browser DELETE /v0/me/phone = %d %s, want 403 PHONE_ONLY", status, body)
	}

	_, qr := fetchRawPairingCode(t, env, alice)
	lanURL, hostKey, invite := pairingEndpoint(t, qr)
	static, err := noise.DH25519.GenerateKeypair(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	phone := dialMobilePhone(t, lanURL, hostKey, static, map[string]any{
		"type": "pair", "invite": invite, "name": "iPhone 16 Pro", "platform": "ios", "device_id": "self-unpair-device-1",
	})
	phoneID, _ := phone.hello["phone_id"].(string)
	if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phoneID+"/approve", nil, ""); status != http.StatusNoContent {
		t.Fatalf("approve = %d %s", status, body)
	}
	phone.awaitControl("approved")

	// Register push grant and preview public key so we verify they are cleared.
	pushKey := make([]byte, 32)
	_, _ = rand.Read(pushKey)
	if status, body, _ := phone.do(http.MethodPut, "/v0/me/phone/push-grant", map[string]any{
		"grant":           "sealed-self-unpair-grant",
		"service_url":     "https://push.example.com",
		"push_public_key": base64.RawURLEncoding.EncodeToString(pushKey),
	}); status != http.StatusNoContent {
		t.Fatalf("put push grant = %d %s", status, body)
	}

	// Open a sibling session with the same key; self-unpair must close both.
	sibling := dialMobilePhone(t, lanURL, hostKey, static, map[string]any{"type": "resume"})
	if sibling.hello["type"] != "welcome" {
		t.Fatalf("sibling resume = %v", sibling.hello)
	}

	// DELETE /v0/me/phones/{id} must remain blocked on mobile.
	if status, body, _ := phone.do(http.MethodDelete, "/v0/me/phones/"+phoneID, nil); status != http.StatusNotFound || !strings.Contains(string(body), "NOT_AVAILABLE_ON_MOBILE") {
		t.Fatalf("mobile DELETE /v0/me/phones/{id} = %d %s, want 404 NOT_AVAILABLE_ON_MOBILE", status, body)
	}

	// DELETE /v0/me/phone delivers 204 cleanly before closing the socket.
	if status, body, reset := phone.do(http.MethodDelete, "/v0/me/phone", nil); status != http.StatusNoContent || len(body) != 0 || reset != "" {
		t.Fatalf("mobile DELETE /v0/me/phone = status=%d body=%q reset=%q, want 204", status, body, reset)
	}
	assertSocketCloses(t, phone, "calling phone session")
	assertSocketCloses(t, sibling, "sibling phone session")

	var removed, pushGrantCleared, pushKeyCleared bool
	var revokedReason string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT p.removed_at IS NOT NULL,
		       p.push_grant IS NULL AND p.push_service_url IS NULL,
		       p.push_public_key IS NULL,
		       coalesce(s.revoked_reason, '')
		FROM paired_phones p
		LEFT JOIN auth_sessions s ON s.id = p.session_id
		WHERE p.id = $1`, phoneID).Scan(&removed, &pushGrantCleared, &pushKeyCleared, &revokedReason); err != nil {
		t.Fatal(err)
	}
	if !removed || !pushGrantCleared || !pushKeyCleared || revokedReason != "phone_removed" {
		t.Fatalf("post-unpair state: removed=%v pushGrantCleared=%v pushKeyCleared=%v revokedReason=%q", removed, pushGrantCleared, pushKeyCleared, revokedReason)
	}
	if items := listPhonesResponse(t, env, alice); len(items) != 0 {
		t.Fatalf("GET /v0/me/phones after self-unpair = %+v, want empty", items)
	}
	resumed := dialMobilePhone(t, lanURL, hostKey, static, map[string]any{"type": "resume"})
	if resumed.hello["code"] != "PHONE_REMOVED" {
		t.Fatalf("resume after self-unpair = %v, want PHONE_REMOVED", resumed.hello)
	}
}

func TestMobileDeviceIDAtomicReplacementOnApproval(t *testing.T) {
	allowParallelIntegrationTest(t)
	env := newPersistentSessionEnvWithConfig(t, testMobileSettings(""))
	alice := env.login("alice", alicePassword)

	// Invalid device_id values are rejected cleanly with BAD_HELLO.
	_, qrBad := fetchRawPairingCode(t, env, alice)
	lanURL, hostKey, inviteBad := pairingEndpoint(t, qrBad)
	badKey, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	badSpace := dialMobilePhone(t, lanURL, hostKey, badKey, map[string]any{
		"type": "pair", "invite": inviteBad, "name": "Bad Phone", "platform": "ios", "device_id": "invalid space",
	})
	if badSpace.hello["code"] != "BAD_HELLO" {
		t.Fatalf("invalid device_id space hello = %v, want BAD_HELLO", badSpace.hello)
	}
	badLong := dialMobilePhone(t, lanURL, hostKey, badKey, map[string]any{
		"type": "pair", "invite": inviteBad, "name": "Bad Phone", "platform": "ios", "device_id": strings.Repeat("x", 65),
	})
	if badLong.hello["code"] != "BAD_HELLO" {
		t.Fatalf("invalid device_id length hello = %v, want BAD_HELLO", badLong.hello)
	}

	// Pair and approve Phone 1 with device_id = dev-alpha.
	_, qr1 := fetchRawPairingCode(t, env, alice)
	lanURL, hostKey, invite1 := pairingEndpoint(t, qr1)
	key1, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	phone1 := dialMobilePhone(t, lanURL, hostKey, key1, map[string]any{
		"type": "pair", "invite": invite1, "name": "iPhone 16 Pro", "platform": "ios", "device_id": "dev-alpha",
	})
	phone1ID, _ := phone1.hello["phone_id"].(string)
	if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phone1ID+"/approve", nil, ""); status != http.StatusNoContent {
		t.Fatalf("approve phone 1 = %d %s", status, body)
	}
	phone1.awaitControl("approved")
	pushKey := make([]byte, 32)
	_, _ = rand.Read(pushKey)
	if status, body, _ := phone1.do(http.MethodPut, "/v0/me/phone/push-grant", map[string]any{
		"grant":           "grant-phone-1",
		"service_url":     "https://push.example.com",
		"push_public_key": base64.RawURLEncoding.EncodeToString(pushKey),
	}); status != http.StatusNoContent {
		t.Fatalf("phone 1 push grant = %d %s", status, body)
	}

	// Pair an expired pending Phone X with the same device_id; approving it must
	// fail with 404 and leave Phone 1 untouched.
	_, qrExpired := fetchRawPairingCode(t, env, alice)
	_, _, inviteExpired := pairingEndpoint(t, qrExpired)
	expiredKey, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	phoneExpired := dialMobilePhone(t, lanURL, hostKey, expiredKey, map[string]any{
		"type": "pair", "invite": inviteExpired, "name": "iPhone Expired", "platform": "ios", "device_id": "dev-alpha",
	})
	phoneExpiredID, _ := phoneExpired.hello["phone_id"].(string)
	if _, err := env.pool.Exec(context.Background(), `UPDATE paired_phones SET created_at = now() - interval '20 minutes' WHERE id = $1`, phoneExpiredID); err != nil {
		t.Fatal(err)
	}
	if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phoneExpiredID+"/approve", nil, ""); status != http.StatusNotFound || !strings.Contains(string(body), "PHONE_NOT_PENDING") {
		t.Fatalf("approve expired phone = %d %s, want 404 PHONE_NOT_PENDING", status, body)
	}
	if status, body, _ := phone1.do(http.MethodGet, "/v0/me", nil); status != http.StatusOK || !strings.Contains(string(body), "alice@example.com") {
		t.Fatalf("phone 1 disrupted by expired approval: %d %s", status, body)
	}

	// Pair Phone 2 with the same device_id; while pending, Phone 1 must keep working.
	_, qr2 := fetchRawPairingCode(t, env, alice)
	_, _, invite2 := pairingEndpoint(t, qr2)
	key2, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	phone2 := dialMobilePhone(t, lanURL, hostKey, key2, map[string]any{
		"type": "pair", "invite": invite2, "name": "iPhone 16 Pro (Re-paired)", "platform": "ios", "device_id": "dev-alpha",
	})
	if phone2.hello["type"] != "pending" {
		t.Fatalf("phone 2 hello = %v, want pending", phone2.hello)
	}
	phone2ID, _ := phone2.hello["phone_id"].(string)
	if status, body, _ := phone1.do(http.MethodGet, "/v0/me", nil); status != http.StatusOK || !strings.Contains(string(body), "alice@example.com") {
		t.Fatalf("phone 1 disrupted while phone 2 pending: %d %s", status, body)
	}
	if items := listPhonesResponse(t, env, alice); len(items) != 2 {
		t.Fatalf("phones while phone 2 pending = %+v, want 2", items)
	}

	// Approving Phone 2 atomically retires Phone 1 and disconnects its socket.
	if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phone2ID+"/approve", nil, ""); status != http.StatusNoContent {
		t.Fatalf("approve phone 2 = %d %s", status, body)
	}
	phone2.awaitControl("approved")
	assertSocketCloses(t, phone1, "replaced phone 1 session")

	if status, body, _ := phone2.do(http.MethodGet, "/v0/me", nil); status != http.StatusOK || !strings.Contains(string(body), "alice@example.com") {
		t.Fatalf("phone 2 /v0/me = %d %s", status, body)
	}
	var oldRemoved, oldPushCleared bool
	var oldRevokedReason string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT p.removed_at IS NOT NULL,
		       p.push_grant IS NULL AND p.push_service_url IS NULL AND p.push_public_key IS NULL,
		       coalesce(s.revoked_reason, '')
		FROM paired_phones p
		LEFT JOIN auth_sessions s ON s.id = p.session_id
		WHERE p.id = $1`, phone1ID).Scan(&oldRemoved, &oldPushCleared, &oldRevokedReason); err != nil {
		t.Fatal(err)
	}
	if !oldRemoved || !oldPushCleared || oldRevokedReason != "phone_removed" {
		t.Fatalf("replaced phone 1 db state: removed=%v pushCleared=%v revokedReason=%q", oldRemoved, oldPushCleared, oldRevokedReason)
	}
	if resumedOld := dialMobilePhone(t, lanURL, hostKey, key1, map[string]any{"type": "resume"}); resumedOld.hello["code"] != "PHONE_REMOVED" {
		t.Fatalf("replaced phone 1 resume = %v, want PHONE_REMOVED", resumedOld.hello)
	}
	items := listPhonesResponse(t, env, alice)
	if len(items) != 1 || items[0].ID != phone2ID || items[0].Status != "approved" {
		t.Fatalf("phones after replacement = %+v, want only %s", items, phone2ID)
	}

	// Concurrent approvals of two pending phones sharing one device_id must
	// serialize without unique-index errors and leave exactly one active row.
	_, qrRaceA := fetchRawPairingCode(t, env, alice)
	_, _, inviteRaceA := pairingEndpoint(t, qrRaceA)
	keyRaceA, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	raceA := dialMobilePhone(t, lanURL, hostKey, keyRaceA, map[string]any{
		"type": "pair", "invite": inviteRaceA, "name": "Race A", "platform": "ios", "device_id": "dev-race",
	})
	raceAID, _ := raceA.hello["phone_id"].(string)

	_, qrRaceB := fetchRawPairingCode(t, env, alice)
	_, _, inviteRaceB := pairingEndpoint(t, qrRaceB)
	keyRaceB, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	raceB := dialMobilePhone(t, lanURL, hostKey, keyRaceB, map[string]any{
		"type": "pair", "invite": inviteRaceB, "name": "Race B", "platform": "ios", "device_id": "dev-race",
	})
	raceBID, _ := raceB.hello["phone_id"].(string)

	start := make(chan struct{})
	statuses := make([]int, 2)
	var wg sync.WaitGroup
	for i, id := range []string{raceAID, raceBID} {
		wg.Add(1)
		go func(idx int, phoneID string) {
			defer wg.Done()
			<-start
			statuses[idx], _, _ = env.request(alice, http.MethodPost, "/v0/me/phones/"+phoneID+"/approve", nil, "")
		}(i, id)
	}
	close(start)
	wg.Wait()
	if statuses[0] != http.StatusNoContent || statuses[1] != http.StatusNoContent {
		t.Fatalf("concurrent approvals statuses = %v, want [204 204]", statuses)
	}
	var activeRace, replacedRace int
	if err := env.pool.QueryRow(context.Background(), `
		SELECT count(*) FILTER (WHERE approved_at IS NOT NULL AND removed_at IS NULL),
		       count(*) FILTER (WHERE removed_at IS NOT NULL)
		FROM paired_phones
		WHERE device_id = 'dev-race'`).Scan(&activeRace, &replacedRace); err != nil {
		t.Fatal(err)
	}
	if activeRace != 1 || replacedRace != 1 {
		t.Fatalf("concurrent device_id approvals left active=%d replaced=%d, want 1 and 1", activeRace, replacedRace)
	}

	// Legacy phones without device_id (NULL) never replace each other.
	legacyIDs := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		_, qrLegacy := fetchRawPairingCode(t, env, alice)
		_, _, inv := pairingEndpoint(t, qrLegacy)
		k, _ := noise.DH25519.GenerateKeypair(rand.Reader)
		p := dialMobilePhone(t, lanURL, hostKey, k, map[string]any{
			"type": "pair", "invite": inv, "name": "Legacy Phone", "platform": "android",
		})
		id, _ := p.hello["phone_id"].(string)
		if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+id+"/approve", nil, ""); status != http.StatusNoContent {
			t.Fatalf("approve legacy phone %d = %d %s", i, status, body)
		}
		legacyIDs = append(legacyIDs, id)
	}
	var activeLegacy int
	if err := env.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM paired_phones
		WHERE id = ANY($1::text[]) AND approved_at IS NOT NULL AND removed_at IS NULL`, legacyIDs).Scan(&activeLegacy); err != nil {
		t.Fatal(err)
	}
	if activeLegacy != 2 {
		t.Fatalf("active legacy NULL device_id phones = %d, want 2", activeLegacy)
	}
}

func TestMobileReviewInviteReplacesSameDeviceID(t *testing.T) {
	allowParallelIntegrationTest(t)
	settings := testMobileSettings("canary")
	reviewRaw := make([]byte, 32)
	_, _ = rand.Read(reviewRaw)
	reviewToken := base64.RawURLEncoding.EncodeToString(reviewRaw)
	settings.Mobile.ReviewInvite = config.MobileReviewInviteConfig{
		Token:        reviewToken,
		AccountEmail: "alice@example.com",
		ExpiresAt:    time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second),
	}
	env := newPersistentSessionEnvWithConfig(t, settings)
	alice := env.login("alice", alicePassword)

	_, qr := fetchRawPairingCode(t, env, alice)
	lanURL, hostKey, _ := pairingEndpoint(t, qr)

	key1, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	first := dialMobilePhone(t, lanURL, hostKey, key1, map[string]any{
		"type": "pair", "invite": reviewToken, "name": "Reviewer iPhone", "platform": "ios", "device_id": "review-dev-1",
	})
	if first.hello["type"] != "welcome" || first.hello["channel"] != "canary" {
		t.Fatalf("first review hello = %v", first.hello)
	}
	firstID, _ := first.hello["phone_id"].(string)

	key2, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	second := dialMobilePhone(t, lanURL, hostKey, key2, map[string]any{
		"type": "pair", "invite": reviewToken, "name": "Reviewer iPhone Re-paired", "platform": "ios", "device_id": "review-dev-1",
	})
	if second.hello["type"] != "welcome" || second.hello["channel"] != "canary" {
		t.Fatalf("second review hello = %v", second.hello)
	}
	secondID, _ := second.hello["phone_id"].(string)
	assertSocketCloses(t, first, "replaced review phone session")

	items := listPhonesResponse(t, env, alice)
	if len(items) != 1 || items[0].ID != secondID {
		t.Fatalf("review phones after same-device re-pair = %+v, want only %s (replacing %s)", items, secondID, firstID)
	}
}

func TestMobileChannelPassthrough(t *testing.T) {
	allowParallelIntegrationTest(t)

	t.Run("canary populates channel in pairing response, QR payload, pending, and welcome", func(t *testing.T) {
		env := newPersistentSessionEnvWithConfig(t, testMobileSettings("canary"))
		alice := env.login("alice", alicePassword)

		response, qr := fetchRawPairingCode(t, env, alice)
		if response["channel"] != "canary" {
			t.Fatalf("pairing API response channel = %v, want canary", response["channel"])
		}
		if qr["channel"] != "canary" {
			t.Fatalf("QR payload channel = %v, want canary", qr["channel"])
		}

		lanURL, hostKey, invite := pairingEndpoint(t, qr)
		static, _ := noise.DH25519.GenerateKeypair(rand.Reader)
		pending := dialMobilePhone(t, lanURL, hostKey, static, map[string]any{
			"type": "pair", "invite": invite, "name": "iPhone 16 Pro", "platform": "ios",
		})
		if pending.hello["type"] != "pending" || pending.hello["channel"] != "canary" {
			t.Fatalf("pending hello = %v, want channel=canary", pending.hello)
		}
		phoneID, _ := pending.hello["phone_id"].(string)
		if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phoneID+"/approve", nil, ""); status != http.StatusNoContent {
			t.Fatalf("approve = %d %s", status, body)
		}
		pending.awaitControl("approved")

		resumed := dialMobilePhone(t, lanURL, hostKey, static, map[string]any{"type": "resume"})
		if resumed.hello["type"] != "welcome" || resumed.hello["channel"] != "canary" {
			t.Fatalf("welcome hello = %v, want channel=canary", resumed.hello)
		}
	})

	t.Run("stable omits channel everywhere", func(t *testing.T) {
		env := newPersistentSessionEnvWithConfig(t, testMobileSettings(""))
		alice := env.login("alice", alicePassword)

		response, qr := fetchRawPairingCode(t, env, alice)
		if _, present := response["channel"]; present {
			t.Fatalf("stable pairing API response unexpectedly included channel: %v", response)
		}
		if _, present := qr["channel"]; present {
			t.Fatalf("stable QR payload unexpectedly included channel: %v", qr)
		}

		lanURL, hostKey, invite := pairingEndpoint(t, qr)
		static, _ := noise.DH25519.GenerateKeypair(rand.Reader)
		pending := dialMobilePhone(t, lanURL, hostKey, static, map[string]any{
			"type": "pair", "invite": invite, "name": "iPhone 16 Pro", "platform": "ios",
		})
		if _, present := pending.hello["channel"]; present {
			t.Fatalf("stable pending hello unexpectedly included channel: %v", pending.hello)
		}
		phoneID, _ := pending.hello["phone_id"].(string)
		if status, _, body := env.request(alice, http.MethodPost, "/v0/me/phones/"+phoneID+"/approve", nil, ""); status != http.StatusNoContent {
			t.Fatalf("approve = %d %s", status, body)
		}
		pending.awaitControl("approved")

		resumed := dialMobilePhone(t, lanURL, hostKey, static, map[string]any{"type": "resume"})
		if _, present := resumed.hello["channel"]; present {
			t.Fatalf("stable welcome hello unexpectedly included channel: %v", resumed.hello)
		}
	})
}
