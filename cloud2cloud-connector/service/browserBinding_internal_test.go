package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2/oauth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRedirectURL = "https://hub.example.com/c2c/connector/api/v1/oauthCallback"

func newTestLinkingRequestHandler(t *testing.T) *RequestHandler {
	rh := newTestRequestHandler(t)
	rh.provisionCache = cache.NewCache[string, ProvisionCacheData]()
	rh.provider = &oauth2.PlgdProvider{
		Config: oauth2.Config{
			Config: oauth.Config{
				AuthURL:     "https://origin.example.com/authorize",
				RedirectURL: testRedirectURL,
			},
		},
	}
	return rh
}

// getRedirect returns the URL and the cookies of a redirect response.
func getRedirect(t *testing.T, w *httptest.ResponseRecorder) (*url.URL, []*http.Cookie) {
	res := w.Result()
	defer func() {
		_ = res.Body.Close()
	}()
	require.Equal(t, http.StatusTemporaryRedirect, res.StatusCode)
	location, err := url.Parse(res.Header.Get("Location"))
	require.NoError(t, err)
	return location, res.Cookies()
}

// startLogin redirects a browser to the login and returns the OAuth state and the cookies of the browser.
func startLogin(t *testing.T, rh *RequestHandler, linkedCloud store.LinkedCloud, hasOrigin bool) (string, []*http.Cookie) {
	linkedAccount := store.LinkedAccount{LinkedCloudID: linkedCloud.ID, UserID: "attacker"}
	if hasOrigin {
		linkedAccount.Data = linkedAccount.Data.SetOrigin(oauth2.Token{
			AccessToken: testOriginAccessToken,
			Expiry:      time.Now().Add(time.Hour),
		})
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/oauthCallback", nil)
	_, err := rh.handleOAuth(w, r, linkedAccount, linkedCloud)
	require.NoError(t, err)
	location, cookies := getRedirect(t, w)
	state := location.Query().Get("state")
	require.NotEmpty(t, state)
	require.Len(t, cookies, 1)
	require.NotContains(t, location.String(), cookies[0].Value)
	return state, cookies
}

func callOAuthCallback(rh *RequestHandler, query url.Values, cookies []*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/oauthCallback?"+query.Encode(), nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	rh.OAuthCallback(w, r)
	return w
}

func TestOAuthCallbackRequiresBrowser(t *testing.T) {
	tests := []struct {
		name         string
		hasOrigin    bool
		cookies      func(own, other []*http.Cookie) []*http.Cookie
		wantCode     int
		wantExchange bool
	}{
		{
			name:     "origin cloud - another browser",
			cookies:  func(_, _ []*http.Cookie) []*http.Cookie { return nil },
			wantCode: http.StatusForbidden,
		},
		{
			name:     "origin cloud - browser with another login",
			cookies:  func(_, other []*http.Cookie) []*http.Cookie { return other },
			wantCode: http.StatusForbidden,
		},
		{
			name:      "target cloud - another browser",
			hasOrigin: true,
			cookies:   func(_, _ []*http.Cookie) []*http.Cookie { return nil },
			wantCode:  http.StatusForbidden,
		},
		{
			name:      "target cloud - browser with another login",
			hasOrigin: true,
			cookies:   func(_, other []*http.Cookie) []*http.Cookie { return other },
			wantCode:  http.StatusForbidden,
		},
		{
			name:      "target cloud - invalid value",
			hasOrigin: true,
			cookies: func(own, other []*http.Cookie) []*http.Cookie {
				return []*http.Cookie{{Name: own[0].Name, Value: other[0].Value}}
			},
			wantCode: http.StatusForbidden,
		},
		{
			name:      "target cloud - same browser",
			hasOrigin: true,
			cookies:   func(own, other []*http.Cookie) []*http.Cookie { return append(other, own...) },
			// the code is exchanged, the test server refuses it
			wantCode:     http.StatusBadRequest,
			wantExchange: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var exchanged atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				exchanged.Store(true)
				// the same redirect URL as in the request for the authorization code
				assert.Equal(t, testRedirectURL, r.FormValue("redirect_uri"))
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer srv.Close()
			rh := newTestLinkingRequestHandler(t)
			linkedCloud := newTestLinkedCloud("cloud", "creator")
			linkedCloud.OAuth.AuthURL = srv.URL + "/authorize"
			linkedCloud.OAuth.TokenURL = srv.URL + "/token"
			state, own := startLogin(t, rh, linkedCloud, tt.hasOrigin)
			_, other := startLogin(t, rh, linkedCloud, tt.hasOrigin)

			query := url.Values{"code": {"code"}, "state": {state}}
			w := callOAuthCallback(rh, query, tt.cookies(own, other))
			require.Equal(t, tt.wantCode, w.Code)
			require.Equal(t, tt.wantExchange, exchanged.Load())
			if tt.wantCode == http.StatusForbidden {
				require.Empty(t, w.Header().Values("Set-Cookie"))
			}
			// the state can be used only once
			w = callOAuthCallback(rh, query, own)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Contains(t, w.Body.String(), "invalid/expired OAuth state")
		})
	}
}

func TestAddLinkedAccountStartsLoginInBrowser(t *testing.T) {
	rh := newTestLinkingRequestHandler(t)
	w := httptest.NewRecorder()
	rh.AddLinkedAccount(w, newTestRequest(t, http.MethodGet, "/api/v1/clouds/cloud/accounts", "user", nil, map[string]string{cloudIDKey: "cloud"}))
	// the client gets a URL of the connector and no OAuth state
	startURL, cookies := getRedirect(t, w)
	require.Empty(t, cookies)
	key := startURL.Query().Get(linkingKey)
	require.NotEmpty(t, key)
	require.Equal(t, testRedirectURL+"?"+url.Values{linkingKey: {key}}.Encode(), startURL.String())

	// the state is created for the browser which opens the URL
	location, cookies := getRedirect(t, callOAuthCallback(rh, startURL.Query(), nil))
	require.Equal(t, "origin.example.com", location.Host)
	state := location.Query().Get("state")
	require.NotEmpty(t, state)
	require.NotEqual(t, key, state)
	require.Len(t, cookies, 1)
	require.Equal(t, browserBindingCookieName(state), cookies[0].Name)

	// the URL can be used only once
	require.Equal(t, http.StatusBadRequest, callOAuthCallback(rh, startURL.Query(), nil).Code)
	// the state does not start the logins
	require.Equal(t, http.StatusBadRequest, callOAuthCallback(rh, url.Values{linkingKey: {state}}, cookies).Code)
}

func TestSetOriginToken(t *testing.T) {
	rh := newTestLinkingRequestHandler(t)
	token := func(owner string) oauth2.Token {
		signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{testOwnerClaim: owner}).SignedString([]byte(testOwnerTokenSecret))
		require.NoError(t, err)
		return oauth2.Token{AccessToken: oauth2.AccessToken(signed), Expiry: time.Now().Add(time.Hour)}
	}
	data := ProvisionCacheData{linkedAccount: store.LinkedAccount{UserID: "attacker"}}

	// another user opened the URL which starts the logins
	got, err := rh.setOriginToken(data, token("victim"))
	require.Error(t, err)
	require.False(t, got.linkedAccount.Data.HasOrigin())
	_, err = rh.setOriginToken(data, oauth2.Token{AccessToken: "invalid"})
	require.Error(t, err)

	got, err = rh.setOriginToken(data, token("attacker"))
	require.NoError(t, err)
	require.True(t, got.linkedAccount.Data.HasOrigin())
}

func TestLinkingKeyIsNotState(t *testing.T) {
	rh := newTestLinkingRequestHandler(t)
	key, err := rh.storeProvisionData(ProvisionCacheData{linkedCloud: newTestLinkedCloud("cloud", "creator")})
	require.NoError(t, err)
	cookies := []*http.Cookie{{Name: browserBindingCookieName(key), Value: ""}}
	w := callOAuthCallback(rh, url.Values{"code": {"code"}, "state": {key}}, cookies)
	require.Equal(t, http.StatusForbidden, w.Code)
}

func TestProvisionDataExpiration(t *testing.T) {
	rh := newTestLinkingRequestHandler(t)
	rh.provisionCache.Store("key", cache.NewElement(ProvisionCacheData{}, time.Now().Add(-time.Second), nil))
	_, ok := rh.pullOutProvisionData("key")
	require.False(t, ok)
}

func TestBrowserBindingCookie(t *testing.T) {
	rh := newTestLinkingRequestHandler(t)
	linkedCloud := newTestLinkedCloud("cloud", "creator")
	// the response mode of the target cloud is not used for the origin cloud
	linkedCloud.OAuth.ResponseMode = responseModeFormPost

	_, cookies := startLogin(t, rh, linkedCloud, false)
	require.True(t, cookies[0].Secure)
	require.True(t, cookies[0].HttpOnly)
	require.Equal(t, "/", cookies[0].Path)
	require.Empty(t, cookies[0].Domain)
	require.Equal(t, http.SameSiteLaxMode, cookies[0].SameSite)

	// the callback is a cross-site POST request
	_, cookies = startLogin(t, rh, linkedCloud, true)
	require.Equal(t, http.SameSiteNoneMode, cookies[0].SameSite)
}
