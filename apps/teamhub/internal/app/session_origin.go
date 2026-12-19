package app

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
)

// rejectCrossOriginSessionWrites prevents a session cookie from authorizing a
// state-changing browser request initiated by an origin outside the configured
// exact-origin allowlist.
//
// CORS controls whether a browser exposes a response to another origin. It
// does not stop a same-site page on another loopback port from submitting a
// simple request with the SameSite=Lax session cookie attached. Requiring an
// allowlisted Origin on authenticated unsafe requests closes that request path
// without affecting non-browser clients, which normally omit Origin.
func (a *App) rejectCrossOriginSessionWrites() gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(a.cfg.CORSAllowedOrigins))
	for _, origin := range a.cfg.CORSAllowedOrigins {
		allowed[origin] = struct{}{}
	}
	return func(c *gin.Context) {
		if isSafeMethod(c.Request.Method) || !hasSessionCookie(c, a.cfg.CookieName) {
			c.Next()
			return
		}

		origin := c.GetHeader("Origin")
		if origin == "" {
			// Keep clients without browser headers working. When Fetch Metadata
			// is present, accept only same-origin or user-initiated requests.
			switch c.GetHeader("Sec-Fetch-Site") {
			case "", "same-origin", "none":
				c.Next()
			default:
				a.rejectSessionOrigin(c)
			}
			return
		}

		canonicalOrigins, err := config.ParseCORSAllowedOrigins(origin)
		if err == nil && len(canonicalOrigins) == 1 {
			if _, ok := allowed[canonicalOrigins[0]]; ok {
				c.Next()
				return
			}
		}
		a.rejectSessionOrigin(c)
	}
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func hasSessionCookie(c *gin.Context, name string) bool {
	_, err := c.Request.Cookie(name)
	return err == nil
}

func (a *App) rejectSessionOrigin(c *gin.Context) {
	a.writeError(c, http.StatusForbidden, "FORBIDDEN", "cross-origin request cannot use a session cookie")
	c.Abort()
}
