package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
)

func TestDecodeJSONStringBytes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"plain ascii", `"Correct-Horse-99!"`, "Correct-Horse-99!"},
		{"escapes", `"a\"b\\c\/d\ne\tf"`, "a\"b\\c/d\ne\tf"},
		{"unicode bmp", `"p\u0041ss\u00e9\u20ac"`, "pAssé€"},
		{"utf16 surrogate pair", `"key\uD83D\uDD11!"`, "key🔑!"},
		{"lone high surrogate preserves next escape", `"\uD800\u0041"`, "\uFFFDA"},
		{"lone low surrogate preserves next escape", `"\uDC00\u0041"`, "\uFFFDA"},
		{"trailing lone high surrogate", `"a\uD800"`, "a\uFFFD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeJSONStringBytes(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("decodeJSONStringBytes(%s) error: %v", tc.raw, err)
			}
			if !bytes.Equal(got, []byte(tc.want)) {
				t.Fatalf("got %q, want %q", string(got), tc.want)
			}
		})
	}

	invalid := []string{`123`, `true`, `"unterminated`, `"bad\xescape"`, "\"ctrl\nchar\"", `"\u123"`}
	for _, raw := range invalid {
		if _, err := decodeJSONStringBytes(json.RawMessage(raw)); err == nil {
			t.Errorf("decodeJSONStringBytes(%s) succeeded, want error", raw)
		}
	}
}

func TestDecodePrivilegedExecSubmitRequest(t *testing.T) {
	t.Parallel()
	digest := string(bytes.Repeat([]byte("a"), 64))

	w := httptest.NewRecorder()
	req, errMsg := decodePrivilegedExecSubmitRequest(w, io.NopCloser(bytes.NewBufferString(`{"expected_version":2,"confirm_digest":"`+digest+`","password":"secret"}`)))
	if errMsg != "" || req.ExpectedVersion != 2 || req.ConfirmDigest != digest || !req.HasPassword || string(req.PasswordBytes) != "secret" {
		t.Fatalf("valid submit decode failed: err=%q req=%+v", errMsg, req)
	}

	badPayloads := []string{
		`{"expected_version":1,"confirm_digest":"` + digest + `","extra":true}`,
		`{"expected_version":1,"confirm_digest":"` + digest + `"} trailing`,
		`{"expected_version":1,"confirm_digest":"` + digest + `","password":"has\nnewline"}`,
		`{"expected_version":1,"confirm_digest":"` + digest + `","password":"   "}`,
		`{"expected_version":1,"confirm_digest":"` + digest + `","password":"` + string(bytes.Repeat([]byte("x"), privilegedExecMaxPasswordBytes+1)) + `"}`,
	}
	for _, payload := range badPayloads {
		if _, errMsg := decodePrivilegedExecSubmitRequest(httptest.NewRecorder(), io.NopCloser(bytes.NewBufferString(payload))); errMsg == "" {
			t.Errorf("expected decode error for payload %q", payload[:min(60, len(payload))])
		}
	}
}

func TestValidatePrivilegedExecBounds(t *testing.T) {
	t.Parallel()
	zero := 0
	okTTL := 120
	okTimeout := 45
	if _, _, ok := validatePrivilegedExecBounds(&zero, nil); ok {
		t.Fatal("expected ttl_seconds=0 to be rejected")
	}
	if _, _, ok := validatePrivilegedExecBounds(nil, &zero); ok {
		t.Fatal("expected exec_timeout_seconds=0 to be rejected")
	}
	ttl, timeout, ok := validatePrivilegedExecBounds(&okTTL, &okTimeout)
	if !ok || ttl.Seconds() != 120 || timeout != 45 {
		t.Fatalf("unexpected bounds result: ok=%v ttl=%v timeout=%d", ok, ttl, timeout)
	}
}

func TestSubmitDecisionPrivilegedExecRequiresLocalDaemonBridge(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("request_id", "req_priv_1")
	c.Params = gin.Params{{Key: "decisionId", Value: "decision_1"}}
	c.Request = httptest.NewRequest(
		http.MethodPost,
		"/v0/decisions/decision_1/privileged-exec",
		bytes.NewBufferString(`{"expected_version":1,"confirm_digest":"`+string(bytes.Repeat([]byte("a"), 64))+`","password":"secret"}`),
	)

	(&App{cfg: config.Config{}}).submitDecisionPrivilegedExec(c)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("LOCAL_DAEMON_REQUIRED")) {
		t.Fatalf("expected LOCAL_DAEMON_REQUIRED in body: %s", w.Body.String())
	}
}

func TestDecodeBase64RoundTripParity(t *testing.T) {
	t.Parallel()
	pw := []byte(`P@ss"w\ord🔑`)
	encoded := make([]byte, base64.StdEncoding.EncodedLen(len(pw)))
	base64.StdEncoding.Encode(encoded, pw)
	decoded := make([]byte, base64.StdEncoding.DecodedLen(len(encoded)))
	n, err := base64.StdEncoding.Decode(decoded, encoded)
	if err != nil || !bytes.Equal(decoded[:n], pw) {
		t.Fatalf("base64 round-trip mismatch: err=%v got=%q", err, string(decoded[:n]))
	}
}
