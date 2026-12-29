package composio

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestLargeGmailDraftUploadsEveryByteWithoutSending drives the full chunked
// upload for every base64url encoding shape a Gmail draft uses:
// base64.RawURLEncoding from the Gmail API and the padded forms of
// base64.URLEncoding that BuildGmailDraftRaw emits. 1<<20 % 3 == 1, so the
// chunk-sized fixture pads with "==" and the +1 fixture pads with "=".
func TestLargeGmailDraftUploadsEveryByteWithoutSending(t *testing.T) {
	encodings := []struct {
		name   string
		size   int
		encode func([]byte) string
		padded bool
	}{
		{"raw", gmailDraftChunkBytes, base64.RawURLEncoding.EncodeToString, false},
		{"padded=", gmailDraftChunkBytes + 1, base64.URLEncoding.EncodeToString, true},
		{"padded==", gmailDraftChunkBytes, base64.URLEncoding.EncodeToString, true},
	}
	for _, encoding := range encodings {
		t.Run(encoding.name, func(t *testing.T) {
			for _, draftID := range []string{"", "r-1"} {
				t.Run("draft="+draftID, func(t *testing.T) {
					message := bytes.Repeat([]byte("attachment\r\n"), (encoding.size+11)/12)[:encoding.size]
					encoded := encoding.encode(message)
					if strings.HasSuffix(encoded, "=") != encoding.padded {
						t.Fatalf("fixture padding shape: padded=%v want %v", strings.HasSuffix(encoded, "="), encoding.padded)
					}
					var uploaded []byte
					var requests []proxyRequest
					path := "/upload/gmail/v1/users/me/drafts"
					method := http.MethodPost
					if draftID != "" {
						path += "/" + draftID
						method = http.MethodPut
					}
					session := "https://www.googleapis.com" + path + "?uploadType=resumable&upload_id=test"
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var request proxyRequest
						if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
							t.Errorf("decode proxy request: %v", err)
							return
						}
						requests = append(requests, request)
						if len(requests) == 1 {
							if request.BinaryBody != nil {
								t.Errorf("session initiation must not carry a chunk: %+v", request)
							}
							_ = json.NewEncoder(w).Encode(proxyResponse{Status: http.StatusOK, Headers: map[string]string{"Location": session}})
							return
						}
						if request.BinaryBody == nil || request.BinaryBody.ContentType != "message/rfc822" {
							t.Errorf("invalid chunk request: %+v", request)
							return
						}
						chunk, err := base64.StdEncoding.DecodeString(request.BinaryBody.Base64)
						if err != nil || len(chunk) > gmailDraftChunkBytes {
							t.Errorf("invalid chunk: size=%d err=%v", len(chunk), err)
							return
						}
						uploaded = append(uploaded, chunk...)
						if len(uploaded) < len(message) {
							_ = json.NewEncoder(w).Encode(proxyResponse{Status: http.StatusPermanentRedirect, Headers: map[string]string{"Range": fmt.Sprintf("bytes=0-%d", len(uploaded)-1)}})
							return
						}
						_, _ = w.Write([]byte(`{"status":200,"data":{"id":"r-1","message":{"id":"m-1","threadId":"t-1"}}}`))
					}))
					defer server.Close()
					client, err := newTestClient(Config{BaseURL: server.URL, APIKey: "test-key", HTTPClient: server.Client()})
					if err != nil {
						t.Fatal(err)
					}
					client.SetConnectionAuthority(func(context.Context, string) (ConnectionBinding, error) {
						return ConnectionBinding{UserID: "owner-1"}, nil
					})
					draft, err := client.SaveGmailDraft(context.Background(), "ca_1", draftID, encoded)
					wantCalls := (len(message)+gmailDraftChunkBytes-1)/gmailDraftChunkBytes + 1 // one session initiation plus one PUT per chunk
					if err != nil || draft.DraftID != "r-1" || !bytes.Equal(uploaded, message) || len(requests) != wantCalls {
						t.Fatalf("upload: draft=%+v err=%v bytes=%d calls=%d want=%d", draft, err, len(uploaded), len(requests), wantCalls)
					}
					assertProxyParameter(t, requests, path, "uploadType", "resumable")
					for i, request := range requests {
						if request.ConnectedAccountID != "ca_1" || request.UserID == "" {
							t.Errorf("request %d: unexpected account binding: %+v", i, request)
						}
						if strings.Contains(request.Endpoint, "/send") {
							t.Errorf("request %d must not touch /send: %s", i, request.Endpoint)
						}
						if i == 0 {
							if request.Endpoint != path || request.Method != method || request.BinaryBody != nil {
								t.Errorf("invalid session initiation: %+v", request)
							}
							assertGmailUploadHeader(t, request, "X-Upload-Content-Length", fmt.Sprint(len(message)))
							continue
						}
						if request.Endpoint != session || request.Method != http.MethodPut || request.BinaryBody == nil || request.BinaryBody.ContentType != "message/rfc822" {
							t.Errorf("invalid chunk request %d: %+v", i, request)
						}
						start := (i - 1) * gmailDraftChunkBytes
						end := min(start+gmailDraftChunkBytes, len(message))
						assertGmailUploadHeader(t, request, "Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, len(message)))
					}
				})
			}
		})
	}
}

func assertGmailUploadHeader(t *testing.T, request proxyRequest, name, value string) {
	t.Helper()
	for _, parameter := range request.Parameters {
		if parameter.Type == "header" && parameter.Name == name && parameter.Value == value {
			return
		}
	}
	t.Errorf("missing upload header %s=%s", name, value)
}

func TestLargeGmailDraftStopsAfterInvalidUploadResponse(t *testing.T) {
	for _, failure := range []string{"location", "range", "transport", "wrong_draft"} {
		t.Run(failure, func(t *testing.T) {
			var calls atomic.Int32
			message := bytes.Repeat([]byte("x"), gmailDraftChunkBytes+1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n == 1 {
					host := "www.googleapis.com"
					if failure == "location" {
						host = "untrusted.example"
					}
					_ = json.NewEncoder(w).Encode(proxyResponse{Status: 200, Headers: map[string]string{"Location": "https://" + host + "/upload/gmail/v1/users/me/drafts/r-1?upload_id=test"}})
					return
				}
				if failure == "transport" {
					connection, _, _ := w.(http.Hijacker).Hijack()
					_ = connection.Close()
					return
				}
				if failure == "range" {
					_, _ = w.Write([]byte(`{"status":308,"headers":{"range":"bytes=0-1"}}`))
					return
				}
				if n == 2 {
					_ = json.NewEncoder(w).Encode(proxyResponse{Status: 308, Headers: map[string]string{"Range": fmt.Sprintf("bytes=0-%d", gmailDraftChunkBytes-1)}})
					return
				}
				_, _ = w.Write([]byte(`{"status":200,"data":{"id":"wrong-id"}}`))
			}))
			defer server.Close()
			client, err := newTestClient(Config{BaseURL: server.URL, APIKey: "restricted-key", HTTPClient: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.SaveGmailDraft(context.Background(), "ca_1", "r-1", base64.RawURLEncoding.EncodeToString(message)); err == nil {
				t.Fatal("invalid upload result was accepted")
			}
			server.Close()
			wantCalls := map[string]int{"location": 1, "range": 2, "transport": 2, "wrong_draft": 3}[failure]
			if got := int(calls.Load()); got != wantCalls {
				t.Fatalf("upload retried or continued: calls=%d want=%d", got, wantCalls)
			}
		})
	}
}
