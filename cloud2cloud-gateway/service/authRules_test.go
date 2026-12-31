package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/plgd-dev/hub/v2/pkg/log"
	pkgHttpJwt "github.com/plgd-dev/hub/v2/pkg/net/http/jwt"
	pkgJwt "github.com/plgd-dev/hub/v2/pkg/security/jwt"
	"github.com/stretchr/testify/require"
)

// scopeValidator treats the token as the value of the scope claim and validates the required scopes.
type scopeValidator struct{}

func (scopeValidator) ParseWithClaims(_ context.Context, token string, claims jwt.Claims) error {
	if c, ok := claims.(*pkgJwt.ScopeClaims); ok {
		(*c)["scope"] = token
	}
	v, ok := claims.(jwt.ClaimsValidator)
	if !ok {
		return nil
	}
	return v.Validate()
}

func TestRequestPath(t *testing.T) {
	tests := []struct {
		uri  string
		want string
	}{
		{uri: "/api/v1/devices", want: "/api/v1/devices"},
		{uri: "/api/v1/devices?content=all", want: "/api/v1/devices"},
		{uri: "/api/v1/devices/a/b?x=/subscriptions", want: "/api/v1/devices/a/b"},
		{uri: "https://host:1234/api/v1/devices?x=1", want: "/api/v1/devices"},
		{uri: "https://host", want: "/"},
		{uri: "*", want: "*"},
	}
	for _, tt := range tests {
		t.Run(tt.uri, func(t *testing.T) {
			require.Equal(t, tt.want, requestPath(tt.uri))
		})
	}
}

func TestAuthRules(t *testing.T) {
	const (
		deviceID = "00000000-0000-0000-0000-000000000001"
		subID    = "10000000-0000-0000-0000-000000000001"
		read     = "r:*"
		write    = "w:*"
	)
	devices := "/api/v1/devices"
	device := devices + "/" + deviceID
	resource := device + "/light/1"

	auth := newAuthInterceptor(scopeValidator{})

	tests := []struct {
		name   string
		method string
		uri    string
		// scopes that are accepted; any other scope set is rejected
		allowRead  bool
		allowWrite bool
	}{
		{name: "retrieve devices", method: http.MethodGet, uri: devices, allowRead: true},
		{name: "retrieve devices with content", method: http.MethodGet, uri: devices + "?content=all", allowRead: true},
		{name: "retrieve device", method: http.MethodGet, uri: device + "?content=base", allowRead: true},
		{name: "retrieve resource", method: http.MethodGet, uri: resource, allowRead: true},
		{name: "retrieve devices subscription", method: http.MethodGet, uri: devices + "/subscriptions/" + subID, allowRead: true},
		{name: "subscribe to devices", method: http.MethodPost, uri: devices + "/subscriptions", allowRead: true},
		{name: "subscribe to device", method: http.MethodPost, uri: device + "/subscriptions", allowRead: true},
		{name: "subscribe to resource", method: http.MethodPost, uri: resource + "/subscriptions", allowRead: true},
		{name: "subscribe to resource with query", method: http.MethodPost, uri: resource + "/subscriptions?a=b", allowRead: true},
		{name: "update resource", method: http.MethodPost, uri: resource, allowWrite: true},
		{name: "update resource with subscriptions in query", method: http.MethodPost, uri: resource + "?x=/subscriptions", allowWrite: true},
		{name: "update resource with subscriptions in query and slash", method: http.MethodPost, uri: resource + "?x=/subscriptions/", allowWrite: true},
		{name: "update resource with prefix in query", method: http.MethodPost, uri: resource + "?/api/v1/devices/subscriptions", allowWrite: true},
		{name: "update resource named subscriptions with query", method: http.MethodPost, uri: device + "/subscriptions/x?a=/subscriptions", allowWrite: true},
		{name: "cancel devices subscription", method: http.MethodDelete, uri: devices + "/subscriptions/" + subID, allowRead: true},
		{name: "cancel device subscription", method: http.MethodDelete, uri: device + "/subscriptions/" + subID, allowRead: true},
		{name: "cancel resource subscription", method: http.MethodDelete, uri: resource + "/subscriptions/" + subID, allowRead: true},
		{name: "delete resource", method: http.MethodDelete, uri: resource},
		{name: "delete with subscription in query", method: http.MethodDelete, uri: resource + "?x=/subscriptions/" + subID},
		{name: "unanchored prefix", method: http.MethodPost, uri: "/x" + devices + "/subscriptions"},
		{name: "unanchored prefix get", method: http.MethodGet, uri: "/x" + devices},
		{name: "invalid device id", method: http.MethodGet, uri: devices + "/notUUID"},
		{name: "unsupported method", method: http.MethodPut, uri: resource},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, sc := range []struct {
				scope string
				want  bool
			}{
				{scope: read, want: tt.allowRead},
				{scope: write, want: tt.allowWrite},
			} {
				ctx := pkgHttpJwt.CtxWithToken(context.Background(), sc.scope)
				_, err := auth(ctx, tt.method, tt.uri)
				if sc.want {
					require.NoError(t, err, "scope %v", sc.scope)
				} else {
					require.Error(t, err, "scope %v", sc.scope)
				}
			}
		})
	}
}

// TestAuthRulesMatchRouter checks with the real router and auth middleware that the query of a request changes
// neither the handler chosen by the router nor the authorization rule.
func TestAuthRulesMatchRouter(t *testing.T) {
	const deviceID = "00000000-0000-0000-0000-000000000001"
	resource := "/api/v1/devices/" + deviceID + "/light/1"
	router := NewHTTP(NewRequestHandler(nil, nil, nil, nil, &destinationPolicy{}, scopeValidator{}, DefaultOwnerClaim), newAuthInterceptor(scopeValidator{}), log.Get())

	tests := []struct {
		name     string
		uri      string
		wantCode int
		wantBody string
		wantHref string
	}{
		// update needs the write scope: rejected before any handler runs
		{name: "update", uri: resource, wantCode: http.StatusUnauthorized, wantBody: "[w:.*] missing", wantHref: "/light/1"},
		{name: "update with subscriptions in query", uri: resource + "?x=/subscriptions", wantCode: http.StatusUnauthorized, wantBody: "[w:.*] missing", wantHref: "/light/1"},
		// subscribe needs the read scope: reaches the subscribe handler, which rejects the empty body
		{name: "subscribe", uri: resource + "/subscriptions", wantCode: http.StatusBadRequest, wantBody: "cannot subscribe to resource", wantHref: "/light/1/subscriptions"},
		{name: "subscribe with query", uri: resource + "/subscriptions?x=1", wantCode: http.StatusBadRequest, wantBody: "cannot subscribe to resource", wantHref: "/light/1/subscriptions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, tt.uri, nil)
			req.Header.Set("Authorization", "bearer r:*")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tt.wantBody)
			require.Equal(t, tt.wantHref, makeHref(splitDevicePath(tt.uri)[1:]))
		})
	}
}
