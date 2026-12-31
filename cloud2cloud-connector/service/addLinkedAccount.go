package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/gorilla/mux"
	cache "github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2/oauth"
)

type LinkedCloudHandler struct {
	linkedCloud store.LinkedCloud
	set         bool
}

const CacheExpiration = time.Minute * 10

// linkingKey is the query parameter of the OAuth callback that starts the logins in the browser.
const linkingKey = "linking"

func (h *LinkedCloudHandler) Handle(ctx context.Context, iter store.LinkedCloudIter) (err error) {
	var s store.LinkedCloud
	if iter.Next(ctx, &s) {
		h.set = true
		h.linkedCloud = s
		return iter.Err()
	}
	return errors.New("not found")
}

func generateRandomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}

// storeProvisionData stores the data under a random key, which can be used only once.
func (rh *RequestHandler) storeProvisionData(data ProvisionCacheData) (string, error) {
	key, err := generateRandomString(32)
	if err != nil {
		return "", errors.New("cannot generate token")
	}
	if _, loaded := rh.provisionCache.LoadOrStore(key, cache.NewElement(data, time.Now().Add(CacheExpiration), nil)); loaded {
		return "", errors.New("cannot store key - collision")
	}
	return key, nil
}

// pullOutProvisionData returns the data stored under the key and removes them.
func (rh *RequestHandler) pullOutProvisionData(key string) (ProvisionCacheData, bool) {
	e, ok := rh.provisionCache.LoadAndDelete(key)
	if !ok || e.IsExpired(time.Now()) {
		return ProvisionCacheData{}, false
	}
	return e.Data(), true
}

// startLinkingURL returns the URL of the connector that starts the logins. The client which adds the linked account
// needs an access token, so it is not always the browser of the user. The OAuth state is created and bound to the
// browser when the browser opens the URL, so nobody else knows the state.
func (rh *RequestHandler) startLinkingURL(key string) (string, error) {
	u, err := url.Parse(rh.provider.Config.RedirectURL)
	if err != nil {
		return "", fmt.Errorf("cannot parse redirect URL: %w", err)
	}
	q := u.Query()
	q.Set(linkingKey, key)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// targetOAuthConfig returns the OAuth configuration of the linked cloud. The redirect URL in the request for
// the token must be the same as in the request for the authorization code.
func (rh *RequestHandler) targetOAuthConfig(linkedCloud store.LinkedCloud) oauth.Config {
	cfg := linkedCloud.OAuth
	if cfg.RedirectURL == "" {
		cfg.RedirectURL = rh.provider.Config.RedirectURL
	}
	return cfg
}

// handleOAuth redirects the browser to the login to the origin cloud or to the target cloud.
func (rh *RequestHandler) handleOAuth(w http.ResponseWriter, r *http.Request, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) (int, error) {
	if linkedAccount.Data.HasOrigin() && linkedAccount.Data.HasTarget() {
		return http.StatusOK, nil
	}
	oauthCfg := rh.provider.Config.Config
	if linkedAccount.Data.HasOrigin() {
		oauthCfg = rh.targetOAuthConfig(linkedCloud)
	}
	browserBinding, err := generateRandomString(32)
	if err != nil {
		return http.StatusInternalServerError, errors.New("cannot generate browser binding")
	}
	state, err := rh.storeProvisionData(ProvisionCacheData{
		linkedAccount:  linkedAccount,
		linkedCloud:    linkedCloud,
		browserBinding: browserBinding,
		responseMode:   oauthCfg.ResponseMode,
	})
	if err != nil {
		return http.StatusInternalServerError, err
	}
	http.SetCookie(w, newBrowserBindingCookie(state, browserBinding, int(CacheExpiration.Seconds()), oauthCfg.ResponseMode))
	http.Redirect(w, r, oauthCfg.AuthCodeURL(state), http.StatusTemporaryRedirect)
	return http.StatusOK, nil
}

func (rh *RequestHandler) addLinkedAccount(w http.ResponseWriter, r *http.Request) (int, error) {
	userID, err := rh.getOwner(r)
	if err != nil {
		return http.StatusUnauthorized, err
	}
	vars := mux.Vars(r)
	cloudID := vars[cloudIDKey]
	linkedCloud, ok := rh.store.LoadCloud(cloudID)
	if !ok {
		return http.StatusBadRequest, fmt.Errorf("invalid param cloud_id %v: not found", cloudID)
	}
	linkedAccount := store.LinkedAccount{
		LinkedCloudID: cloudID,
		UserID:        userID,
	}
	if linkedAccount.LinkedCloudID == "" {
		return http.StatusBadRequest, errors.New("invalid cloud_id")
	}
	key, err := rh.storeProvisionData(ProvisionCacheData{
		linkedAccount: linkedAccount,
		linkedCloud:   linkedCloud,
	})
	if err != nil {
		return http.StatusInternalServerError, err
	}
	startURL, err := rh.startLinkingURL(key)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	http.Redirect(w, r, startURL, http.StatusTemporaryRedirect)
	return http.StatusOK, nil
}

func (rh *RequestHandler) AddLinkedAccount(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.addLinkedAccount(w, r)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot add linked account: %w", err), statusCode, w)
	}
}
