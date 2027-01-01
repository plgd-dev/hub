package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/mux"
	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	kitNetGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2/oauth"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
)

const (
	testOwnerClaim         = "sub"
	testCloudClientSecret  = "CLOUD-CLIENT-SECRET"
	testOriginAccessToken  = "ORIGIN-ACCESS-TOKEN"
	testOriginRefreshToken = "ORIGIN-REFRESH-TOKEN"
	testTargetAccessToken  = "TARGET-ACCESS-TOKEN"
	testTargetRefreshToken = "TARGET-REFRESH-TOKEN"
	testSigningSecret      = "SIGNING-SECRET"
)

// testDB is a store.Store which keeps nothing.
type testDB struct{}

func (testDB) UpdateLinkedCloud(context.Context, store.LinkedCloud) error { return nil }
func (testDB) InsertLinkedCloud(context.Context, store.LinkedCloud) error { return nil }
func (testDB) RemoveLinkedCloud(context.Context, string) error            { return nil }
func (testDB) LoadLinkedClouds(context.Context, store.Query, store.LinkedCloudHandler) error {
	return nil
}
func (testDB) UpdateLinkedAccount(context.Context, store.LinkedAccount) error { return nil }
func (testDB) InsertLinkedAccount(context.Context, store.LinkedAccount) error { return nil }
func (testDB) RemoveLinkedAccount(context.Context, string) error              { return nil }
func (testDB) LoadLinkedAccounts(context.Context, store.Query, store.LinkedAccountHandler) error {
	return nil
}
func (testDB) Close(context.Context) error { return nil }

func newTestLinkedCloud(id, ownerID string) store.LinkedCloud {
	return store.LinkedCloud{
		ID:   id,
		Name: id,
		OAuth: oauth.Config{
			ClientID:     "clientID",
			ClientSecret: testCloudClientSecret,
		},
		// the endpoint is never called by the tests
		Endpoint: store.Endpoint{URL: "https://127.0.0.1:1"},
		OwnerID:  ownerID,
	}
}

func newTestLinkedAccount(id, userID string) store.LinkedAccount {
	return store.LinkedAccount{
		ID:            id,
		LinkedCloudID: "cloud",
		UserID:        userID,
		Data: store.MakeLinkedAccountData(oauth2.Token{
			AccessToken:  testOriginAccessToken,
			RefreshToken: testOriginRefreshToken,
			Expiry:       time.Now().Add(time.Hour),
		}, oauth2.Token{
			AccessToken:  testTargetAccessToken,
			RefreshToken: testTargetRefreshToken,
			Expiry:       time.Now().Add(time.Hour),
		}),
	}
}

func newTestRequestHandler(t *testing.T, administrators ...string) *RequestHandler {
	s := &Store{cache: NewCache(), db: testDB{}}
	for _, c := range []store.LinkedCloud{newTestLinkedCloud("cloud", "creator"), newTestLinkedCloud("legacy", "")} {
		s.cache.LoadOrCreateCloud(c)
	}
	for _, a := range []store.LinkedAccount{
		newTestLinkedAccount("victimAccount", "victim"),
		newTestLinkedAccount("attackerAccount", "attacker"),
	} {
		_, _, err := s.cache.LoadOrCreateLinkedAccount(a)
		require.NoError(t, err)
	}
	_, _, err := s.LoadOrCreateSubscription(Subscription{
		ID:              "sub",
		Type:            Type_Devices,
		LinkedAccountID: "victimAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "corr",
	})
	require.NoError(t, err)
	administratorsMap := make(map[string]struct{})
	for _, a := range administrators {
		administratorsMap[a] = struct{}{}
	}
	return &RequestHandler{
		ownerClaim:         testOwnerClaim,
		validator:          hmacOwnerValidator{},
		administrators:     administratorsMap,
		maxRequestBodySize: DefaultMaxRequestBodySize,
		maxEventAge:        DefaultMaxEventAge,
		store:              s,
		subManager: &SubscriptionManager{
			store:               s,
			cache:               cache.NewCache[string, SubscriptionData](),
			devicesSubscription: newTestDevicesSubscription(s),
		},
		tracerProvider: noop.NewTracerProvider(),
	}
}

// newTestRequest creates a request as the auth middleware passes it to the handlers.
func newTestRequest(t *testing.T, method, target, owner string, body io.Reader, vars map[string]string) *http.Request {
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{testOwnerClaim: owner}).SignedString([]byte(testOwnerTokenSecret))
	require.NoError(t, err)
	r := httptest.NewRequestWithContext(context.Background(), method, target, body)
	r.Header.Set("Authorization", "bearer "+token)
	r = r.WithContext(kitNetGrpc.CtxWithToken(r.Context(), token))
	if vars != nil {
		r = mux.SetURLVars(r, vars)
	}
	return r
}

func requireNoSecrets(t *testing.T, body string) {
	for _, secret := range []string{testCloudClientSecret, testOriginAccessToken, testOriginRefreshToken, testTargetAccessToken, testTargetRefreshToken, testSigningSecret} {
		require.NotContains(t, body, secret)
	}
}

func TestRetrieveLinkedClouds(t *testing.T) {
	tests := []struct {
		name            string
		owner           string
		administrators  []string
		wantAccounts    []string
		notWantAccounts []string
	}{
		{
			name:            "user sees only own accounts",
			owner:           "attacker",
			wantAccounts:    []string{"attackerAccount"},
			notWantAccounts: []string{"victimAccount"},
		},
		{
			name:            "user without accounts",
			owner:           "nobody",
			notWantAccounts: []string{"victimAccount", "attackerAccount"},
		},
		{
			name:           "administrator sees all accounts",
			owner:          "admin",
			administrators: []string{"admin"},
			wantAccounts:   []string{"victimAccount", "attackerAccount"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rh := newTestRequestHandler(t, tt.administrators...)
			w := httptest.NewRecorder()
			rh.RetrieveLinkedClouds(w, newTestRequest(t, http.MethodGet, "/api/v1/clouds", tt.owner, nil, nil))
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()
			requireNoSecrets(t, body)
			require.Contains(t, body, `"cloud"`)
			require.Contains(t, body, `"legacy"`)
			for _, a := range tt.wantAccounts {
				require.Contains(t, body, a)
			}
			for _, a := range tt.notWantAccounts {
				require.NotContains(t, body, a)
			}
		})
	}
}

func TestDeleteLinkedAccount(t *testing.T) {
	tests := []struct {
		name           string
		owner          string
		administrators []string
		accountID      string
		wantCode       int
	}{
		{name: "other user", owner: "attacker", accountID: "victimAccount", wantCode: http.StatusForbidden},
		{name: "owner", owner: "victim", accountID: "victimAccount", wantCode: http.StatusOK},
		{name: "administrator", owner: "admin", administrators: []string{"admin"}, accountID: "victimAccount", wantCode: http.StatusOK},
		{name: "not found", owner: "victim", accountID: "unknown", wantCode: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rh := newTestRequestHandler(t, tt.administrators...)
			w := httptest.NewRecorder()
			rh.DeleteLinkedAccount(w, newTestRequest(t, http.MethodDelete, "/api/v1/clouds/cloud/accounts/"+tt.accountID, tt.owner, nil,
				map[string]string{cloudIDKey: "cloud", accountIDKey: tt.accountID}))
			require.Equal(t, tt.wantCode, w.Code)
			_, exists := rh.store.LoadLinkedAccount("cloud", "victimAccount")
			require.Equal(t, tt.wantCode != http.StatusOK, exists)
		})
	}
}

func TestDeleteLinkedCloud(t *testing.T) {
	tests := []struct {
		name           string
		owner          string
		administrators []string
		cloudID        string
		wantCode       int
	}{
		{name: "other user", owner: "attacker", cloudID: "cloud", wantCode: http.StatusForbidden},
		{name: "creator", owner: "creator", cloudID: "cloud", wantCode: http.StatusOK},
		{name: "administrator", owner: "admin", administrators: []string{"admin"}, cloudID: "cloud", wantCode: http.StatusOK},
		{name: "cloud without creator", owner: "attacker", cloudID: "legacy", wantCode: http.StatusForbidden},
		{name: "cloud without creator by administrator", owner: "admin", administrators: []string{"admin"}, cloudID: "legacy", wantCode: http.StatusOK},
		{name: "not found", owner: "admin", administrators: []string{"admin"}, cloudID: "unknown", wantCode: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rh := newTestRequestHandler(t, tt.administrators...)
			// the linked accounts are removed so no cancel request is sent to the linked cloud
			for _, a := range []string{"victimAccount", "attackerAccount"} {
				_, ok := rh.store.cache.PullOutLinkedAccount("cloud", a)
				require.True(t, ok)
			}
			w := httptest.NewRecorder()
			rh.DeleteLinkedCloud(w, newTestRequest(t, http.MethodDelete, "/api/v1/clouds/"+tt.cloudID, tt.owner, nil,
				map[string]string{cloudIDKey: tt.cloudID}))
			require.Equal(t, tt.wantCode, w.Code)
			_, exists := rh.store.LoadCloud(tt.cloudID)
			require.Equal(t, tt.wantCode == http.StatusForbidden, exists)
		})
	}
}

func TestAddLinkedCloud(t *testing.T) {
	const body = `{"name":"new","oauth":{"clientId":"c","clientSecret":"` + testCloudClientSecret + `"},"endpoint":{"url":"https://new"}}`
	tests := []struct {
		name           string
		owner          string
		administrators []string
		body           string
		maxBodySize    int64
		wantCode       int
	}{
		{name: "any user without administrators", owner: "user", body: body, wantCode: http.StatusOK},
		{name: "administrator", owner: "admin", administrators: []string{"admin"}, body: body, wantCode: http.StatusOK},
		{name: "not administrator", owner: "user", administrators: []string{"admin"}, body: body, wantCode: http.StatusForbidden},
		{name: "body too large", owner: "user", body: body, maxBodySize: 16, wantCode: http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rh := newTestRequestHandler(t, tt.administrators...)
			if tt.maxBodySize > 0 {
				rh.maxRequestBodySize = tt.maxBodySize
			}
			w := httptest.NewRecorder()
			rh.AddLinkedCloud(w, newTestRequest(t, http.MethodPost, "/api/v1/clouds", tt.owner, strings.NewReader(tt.body), nil))
			require.Equal(t, tt.wantCode, w.Code)
			requireNoSecrets(t, w.Body.String())
			if tt.wantCode != http.StatusOK {
				return
			}
			var created *store.LinkedCloud
			for _, c := range rh.store.cache.DumpClouds() {
				if c.linkedCloud.Name == "new" {
					created = &c.linkedCloud
				}
			}
			require.NotNil(t, created)
			require.Equal(t, tt.owner, created.OwnerID)
		})
	}
}

func TestAddLinkedCloudIgnoresOwnerFromBody(t *testing.T) {
	rh := newTestRequestHandler(t)
	w := httptest.NewRecorder()
	body := `{"name":"new","OwnerID":"victim","ownerId":"victim","oauth":{"clientId":"c","clientSecret":"s"},"endpoint":{"url":"https://new"}}`
	rh.AddLinkedCloud(w, newTestRequest(t, http.MethodPost, "/api/v1/clouds", "user", strings.NewReader(body), nil))
	require.Equal(t, http.StatusOK, w.Code)
	for _, c := range rh.store.cache.DumpClouds() {
		if c.linkedCloud.Name == "new" {
			require.Equal(t, "user", c.linkedCloud.OwnerID)
		}
	}
}
