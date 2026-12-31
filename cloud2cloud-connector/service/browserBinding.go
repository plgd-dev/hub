package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
)

// The __Host- prefix lets only this host set the cookie, over a secure connection and for the whole host.
const browserBindingCookiePrefix = "__Host-c2c-linking-"

const responseModeFormPost = "form_post"

var errInvalidBrowserBinding = errors.New("the login to the target cloud must be finished in the browser which logged in to the origin cloud")

// browserBindingCookieName returns the name for the OAuth state, so more accounts can be linked at once.
func browserBindingCookieName(state string) string {
	sum := sha256.Sum256([]byte(state))
	return browserBindingCookiePrefix + hex.EncodeToString(sum[:16])
}

func newBrowserBindingCookie(state, value string, maxAge int, linkedCloud store.LinkedCloud) *http.Cookie {
	sameSite := http.SameSiteLaxMode
	if linkedCloud.OAuth.ResponseMode == responseModeFormPost {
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

// checkBrowserBinding verifies that the callback of the target cloud comes from the browser which finished the
// login to the origin cloud. The owner of that login was verified, but the authorization code of the target cloud
// says nothing about the user who started the linking.
func checkBrowserBinding(r *http.Request, state string, data ProvisionCacheData) error {
	if !data.linkedAccount.Data.HasOrigin() {
		return nil
	}
	cookie, err := r.Cookie(browserBindingCookieName(state))
	if err != nil {
		return errInvalidBrowserBinding
	}
	if data.browserBinding == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(data.browserBinding)) != 1 {
		return errInvalidBrowserBinding
	}
	return nil
}
