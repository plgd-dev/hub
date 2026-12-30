package serverMux_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/plgd-dev/hub/v2/http-gateway/serverMux"
	pkgHttp "github.com/plgd-dev/hub/v2/pkg/net/http"
	pkgHttpJwt "github.com/plgd-dev/hub/v2/pkg/net/http/jwt"
	"github.com/stretchr/testify/require"
)

type rejectValidator struct{}

func (rejectValidator) ParseWithClaims(context.Context, string, jwt.Claims) error {
	return errors.New("invalid token")
}

func TestRouterWhiteList(t *testing.T) {
	auth := pkgHttpJwt.NewInterceptorWithValidator(rejectValidator{}, pkgHttp.NewDefaultAuthorizationRules("/svc/api/v1"), pkgHttpJwt.RequestMatcher{
		Method: http.MethodGet,
		URI:    regexp.MustCompile(regexp.QuoteMeta("/svc/.well-known/jwks.json")),
	})
	r := serverMux.NewRouter(nil, auth)
	r.PathPrefix("/").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	tests := []struct {
		name     string
		target   string
		wantCode int
	}{
		{name: "public", target: "/svc/.well-known/jwks.json", wantCode: http.StatusOK},
		{name: "public with trailing slash", target: "/svc/.well-known/jwks.json/", wantCode: http.StatusOK},
		{name: "protected", target: "/svc/api/v1/tokens", wantCode: http.StatusUnauthorized},
		{name: "protected with public path in query", target: "/svc/api/v1/tokens?x=/svc/.well-known/jwks.json", wantCode: http.StatusUnauthorized},
		// the router redirects to the cleaned path, which is then authorized
		{name: "protected with public path prefix", target: "/svc/.well-known/jwks.json/../../api/v1/tokens", wantCode: http.StatusMovedPermanently},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tt.target, nil)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			require.Equal(t, tt.wantCode, rec.Code)
		})
	}
}
