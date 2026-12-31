package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	"github.com/stretchr/testify/require"
)

// startTargetLogin links an account up to the redirect to the target cloud and returns the OAuth state and the
// cookies of the browser which finished the login to the origin cloud.
func startTargetLogin(t *testing.T, rh *RequestHandler, linkedCloud store.LinkedCloud) (string, []*http.Cookie) {
	linkedAccount := store.LinkedAccount{LinkedCloudID: linkedCloud.ID, UserID: "attacker"}
	linkedAccount.Data = linkedAccount.Data.SetOrigin(oauth2.Token{
		AccessToken: testOriginAccessToken,
		Expiry:      time.Now().Add(time.Hour),
	})
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/oauthCallback", nil)
	_, err := rh.handleOAuth(w, r, linkedAccount, linkedCloud)
	require.NoError(t, err)
	res := w.Result()
	defer func() {
		_ = res.Body.Close()
	}()
	require.Equal(t, http.StatusTemporaryRedirect, res.StatusCode)
	location, err := url.Parse(res.Header.Get("Location"))
	require.NoError(t, err)
	state := location.Query().Get("state")
	require.NotEmpty(t, state)
	cookies := res.Cookies()
	require.Len(t, cookies, 1)
	require.NotContains(t, location.String(), cookies[0].Value)
	return state, cookies
}

func TestOAuthCallbackOfTargetCloudRequiresBrowser(t *testing.T) {
	tests := []struct {
		name         string
		cookies      func(own, other []*http.Cookie) []*http.Cookie
		wantCode     int
		wantExchange bool
	}{
		{
			name:     "another browser",
			cookies:  func(_, _ []*http.Cookie) []*http.Cookie { return nil },
			wantCode: http.StatusForbidden,
		},
		{
			name:     "browser with a login of another account",
			cookies:  func(_, other []*http.Cookie) []*http.Cookie { return other },
			wantCode: http.StatusForbidden,
		},
		{
			name: "invalid value",
			cookies: func(own, other []*http.Cookie) []*http.Cookie {
				return []*http.Cookie{{Name: own[0].Name, Value: other[0].Value}}
			},
			wantCode: http.StatusForbidden,
		},
		{
			name:    "same browser",
			cookies: func(own, other []*http.Cookie) []*http.Cookie { return append(other, own...) },
			// the code is exchanged, the test server refuses it
			wantCode:     http.StatusBadRequest,
			wantExchange: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var exchanged atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				exchanged.Store(true)
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer srv.Close()
			rh := newTestRequestHandler(t)
			rh.provisionCache = cache.NewCache[string, ProvisionCacheData]()
			linkedCloud := newTestLinkedCloud("cloud", "creator")
			linkedCloud.OAuth.AuthURL = srv.URL + "/authorize"
			linkedCloud.OAuth.TokenURL = srv.URL + "/token"
			linkedCloud.OAuth.RedirectURL = "https://hub.example.com/api/v1/oauthCallback"
			state, own := startTargetLogin(t, rh, linkedCloud)
			_, other := startTargetLogin(t, rh, linkedCloud)

			r := httptest.NewRequestWithContext(context.Background(), http.MethodGet,
				"/api/v1/oauthCallback?code=code&state="+url.QueryEscape(state), nil)
			for _, c := range tt.cookies(own, other) {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			rh.OAuthCallback(w, r)
			require.Equal(t, tt.wantCode, w.Code)
			require.Equal(t, tt.wantExchange, exchanged.Load())
			// the state can be used only once
			require.Nil(t, rh.provisionCache.Load(state))
		})
	}
}

func TestBrowserBindingCookie(t *testing.T) {
	rh := newTestRequestHandler(t)
	rh.provisionCache = cache.NewCache[string, ProvisionCacheData]()
	linkedCloud := newTestLinkedCloud("cloud", "creator")
	linkedCloud.OAuth.RedirectURL = "https://hub.example.com/api/v1/oauthCallback"

	_, cookies := startTargetLogin(t, rh, linkedCloud)
	require.True(t, cookies[0].Secure)
	require.True(t, cookies[0].HttpOnly)
	require.Equal(t, "/", cookies[0].Path)
	require.Empty(t, cookies[0].Domain)
	require.Equal(t, http.SameSiteLaxMode, cookies[0].SameSite)

	// the callback is a cross-site POST request
	linkedCloud.OAuth.ResponseMode = responseModeFormPost
	_, cookies = startTargetLogin(t, rh, linkedCloud)
	require.Equal(t, http.SameSiteNoneMode, cookies[0].SameSite)
}
