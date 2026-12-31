package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
)

// The __Host- prefix lets only this host set the cookie, over a secure connection and for the whole host.
const browserBindingCookiePrefix = "__Host-c2c-linking-"

const responseModeFormPost = "form_post"

var errInvalidBrowserBinding = errors.New("the linking of the account must be finished in the browser which started it")

// browserBindingCookieName returns the name for the OAuth state, so more accounts can be linked at once.
func browserBindingCookieName(state string) string {
	sum := sha256.Sum256([]byte(state))
	return browserBindingCookiePrefix + hex.EncodeToString(sum[:16])
}

func newBrowserBindingCookie(state, value string, maxAge int, responseMode string) *http.Cookie {
	sameSite := http.SameSiteLaxMode
	if responseMode == responseModeFormPost {
		// the callback is a cross-site POST request, which does not carry a Lax cookie
		sameSite = http.SameSiteNoneMode
	}
	return &http.Cookie{ //nolint:gosec // G124: SameSite is None only for the form_post response mode
		Name:     browserBindingCookieName(state),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: sameSite,
	}
}

// checkBrowserBinding verifies that the callback comes from the browser which was redirected to the login. Neither
// the state nor the authorization code says it: both can be sent to another user in a link to the callback.
func checkBrowserBinding(r *http.Request, state string, data ProvisionCacheData) error {
	cookie, err := r.Cookie(browserBindingCookieName(state))
	if err != nil {
		return errInvalidBrowserBinding
	}
	if data.browserBinding == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(data.browserBinding)) != 1 {
		return errInvalidBrowserBinding
	}
	return nil
}
