package auth

import (
	"math"
	"net/http"
	"time"

	"github.com/aytan04/studya/internal/config"
)

// refreshCookieName is the cookie that carries the refresh token. Response
// bodies carry it too, for clients without cookies (see TokenPair).
const refreshCookieName = "refresh_token"

// setRefreshCookie puts the refresh token in its cookie until expiresAt, the
// token's expiry. path is the auth routes' prefix, which RegisterRoutes
// records, so the browser sends the cookie to them and to no other route.
func setRefreshCookie(w http.ResponseWriter, cfg *config.Config, path, token string, expiresAt time.Time) {
	c := newRefreshCookie(cfg, path) //nolint:gosec // G124: the attributes are newRefreshCookie's, see there
	c.Value = token
	c.Expires = expiresAt
	// Rounded up, so the cookie never goes before the token does.
	c.MaxAge = int(math.Ceil(time.Until(expiresAt).Seconds()))
	http.SetCookie(w, c)
}

// clearRefreshCookie tells the browser to drop the refresh cookie.
func clearRefreshCookie(w http.ResponseWriter, cfg *config.Config, path string) {
	c := newRefreshCookie(cfg, path) //nolint:gosec // G124: the attributes are newRefreshCookie's, see there
	// Sent as Max-Age=0: drop it now.
	c.MaxAge = -1
	http.SetCookie(w, c)
}

// newRefreshCookie is the refresh cookie without a value or lifetime. A
// browser replaces or drops a cookie only for the same name, path and domain,
// so setting and clearing both start from here.
//
// gosec (G124) wants Secure always on. It is on in production. In
// development the API runs on plain http, and a browser sends a Secure
// cookie only over https (some make an exception for localhost, not all).
func newRefreshCookie(cfg *config.Config, path string) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure is on in production, see above
		Name:     refreshCookieName,
		Path:     path,
		Domain:   cfg.CookieDomain,   // empty: only the API's own host gets it
		Secure:   cfg.IsProduction(), // HTTPS only
		HttpOnly: true,               // page scripts cannot read it
		// Other sites' POSTs, such as a forged /refresh or /logout, never carry it.
		SameSite: http.SameSiteLaxMode,
	}
}
