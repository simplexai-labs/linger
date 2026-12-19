package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
)

func TestRejectCrossOriginSessionWrites(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &App{cfg: config.ForTest(func(c *config.Config) {
		c.CookieName = "teamhub_session"
		c.CORSAllowedOrigins = []string{
			"https://app.example.test",
			"http://localhost:3000",
			"http://127.0.0.1:3000",
			"http://[::1]:3000",
		}
	})}
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("request_id", "test-request")
	}, a.rejectCrossOriginSessionWrites(), a.cors())
	writes := 0
	engine.POST("/v0/messages", func(c *gin.Context) {
		writes++
		c.Status(http.StatusNoContent)
	})
	engine.GET("/v0/messages", func(c *gin.Context) { c.Status(http.StatusOK) })

	tests := []struct {
		name       string
		method     string
		origin     string
		fetchSite  string
		withCookie bool
		want       int
	}{
		{"configured origin", http.MethodPost, "https://app.example.test", "same-origin", true, http.StatusNoContent},
		{"loopback IPv4", http.MethodPost, "http://127.0.0.1:3000", "same-site", true, http.StatusNoContent},
		{"loopback IPv6", http.MethodPost, "http://[::1]:3000", "same-site", true, http.StatusNoContent},
		{"different port", http.MethodPost, "http://localhost:9999", "same-site", true, http.StatusForbidden},
		{"different IPv6 port", http.MethodPost, "http://[::1]:9999", "same-site", true, http.StatusForbidden},
		{"cross-site form", http.MethodPost, "https://another.example", "cross-site", true, http.StatusForbidden},
		{"opaque origin", http.MethodPost, "null", "", true, http.StatusForbidden},
		{"malformed origin", http.MethodPost, "https://app.example.test/path", "", true, http.StatusForbidden},
		{"cross-site without origin", http.MethodPost, "", "cross-site", true, http.StatusForbidden},
		{"same-site without origin", http.MethodPost, "", "same-site", true, http.StatusForbidden},
		{"unknown fetch metadata", http.MethodPost, "", "unknown", true, http.StatusForbidden},
		{"mixed-case fetch metadata", http.MethodPost, "", "Same-Origin", true, http.StatusForbidden},
		{"same-origin without origin", http.MethodPost, "", "same-origin", true, http.StatusNoContent},
		{"direct navigation", http.MethodPost, "", "none", true, http.StatusNoContent},
		{"non-browser client", http.MethodPost, "", "", true, http.StatusNoContent},
		{"no session cookie", http.MethodPost, "http://localhost:9999", "same-site", false, http.StatusNoContent},
		{"safe method", http.MethodGet, "http://localhost:9999", "same-site", true, http.StatusOK},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/v0/messages", http.NoBody)
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			if test.fetchSite != "" {
				request.Header.Set("Sec-Fetch-Site", test.fetchSite)
			}
			if test.withCookie {
				request.AddCookie(&http.Cookie{Name: "teamhub_session", Value: "session-token"})
			}
			response := httptest.NewRecorder()

			writes = 0
			engine.ServeHTTP(response, request)

			wantWrites := 0
			if test.method == http.MethodPost && test.want == http.StatusNoContent {
				wantWrites = 1
			}
			if writes != wantWrites {
				t.Fatalf("POST handler ran %d times, want %d", writes, wantWrites)
			}
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%s", response.Code, test.want, response.Body.String())
			}
			if test.want == http.StatusForbidden {
				if response.Header().Get("Access-Control-Allow-Origin") != "" {
					t.Fatal("rejected request received CORS permission")
				}
				var body struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode error response: %v", err)
				}
				if body.Error.Code != "FORBIDDEN" {
					t.Fatalf("error code=%q want FORBIDDEN", body.Error.Code)
				}
			}
		})
	}
}
