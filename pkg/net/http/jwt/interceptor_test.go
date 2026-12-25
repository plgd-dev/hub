package jwt_test

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	pkgHttpJwt "github.com/plgd-dev/hub/v2/pkg/net/http/jwt"
	"github.com/stretchr/testify/require"
)

type rejectValidator struct{}

func (rejectValidator) ParseWithClaims(context.Context, string, jwt.Claims) error {
	return errors.New("invalid token")
}

func TestInterceptorWhiteList(t *testing.T) {
	whiteList := []pkgHttpJwt.RequestMatcher{
		{
			Method: http.MethodGet,
			URI:    regexp.MustCompile(regexp.QuoteMeta("/svc/.well-known/jwks.json")),
		},
		{
			Method: http.MethodPost,
			URI:    regexp.MustCompile(regexp.QuoteMeta("/svc/api/v1/token")),
		},
		{
			Method: http.MethodGet,
			URI:    regexp.MustCompile(regexp.QuoteMeta("/svc/api/v1/crl") + `\/[^\/]+`),
		},
	}
	auth := pkgHttpJwt.NewInterceptorWithValidator(rejectValidator{}, nil, whiteList...)
	// everything except /api/... is public, as in http-gateway with UI enabled
	uiAuth := pkgHttpJwt.NewInterceptorWithValidator(rejectValidator{}, nil, pkgHttpJwt.RequestMatcher{
		Method: http.MethodGet,
		URI:    regexp.MustCompile(`^\/(a$|[^a].*|ap$|a[^p].*|ap[^i].*|api[^/].*)$`),
	})

	tests := []struct {
		name   string
		method string
		uri    string
		ui     bool
		public bool
	}{
		{name: "jwks", method: http.MethodGet, uri: "/svc/.well-known/jwks.json", public: true},
		{name: "jwks with query", method: http.MethodGet, uri: "/svc/.well-known/jwks.json?a=b", public: true},
		{name: "jwks trailing slash", method: http.MethodGet, uri: "/svc/.well-known/jwks.json/", public: true},
		{name: "jwks duplicate trailing slashes", method: http.MethodGet, uri: "/svc/.well-known/jwks.json//"},
		{name: "jwks absolute form", method: http.MethodGet, uri: "http://host/svc/.well-known/jwks.json", public: true},
		{name: "jwks wrong method", method: http.MethodDelete, uri: "/svc/.well-known/jwks.json"},
		{name: "token", method: http.MethodPost, uri: "/svc/api/v1/token", public: true},
		{name: "token method case", method: "post", uri: "/svc/api/v1/token", public: true},
		{name: "token prefix", method: http.MethodPost, uri: "/svc/api/v1/tokens"},
		{name: "token as suffix", method: http.MethodPost, uri: "/x/svc/api/v1/token"},
		{name: "crl", method: http.MethodGet, uri: "/svc/api/v1/crl/issuer", public: true},
		{name: "crl subpath", method: http.MethodGet, uri: "/svc/api/v1/crl/issuer/x"},
		{name: "crl empty id", method: http.MethodGet, uri: "/svc/api/v1/crl/"},
		{name: "public path in query", method: http.MethodGet, uri: "/api/v1/records?x=/svc/.well-known/jwks.json"},
		{name: "public path in query of public prefix", method: http.MethodGet, uri: "/api/v1/records?x=/svc/api/v1/crl/a"},
		{name: "public path in fragment", method: http.MethodGet, uri: "/api/v1/records#/svc/.well-known/jwks.json"},
		{name: "dot segments", method: http.MethodGet, uri: "/svc/api/v1/crl/../../../api/v1/records"},
		{name: "encoded dot segments", method: http.MethodGet, uri: "/svc/api/v1/crl/%2e%2e/records"},
		{name: "encoded slash", method: http.MethodGet, uri: "/svc/api/v1/crl/a%2Fb"},
		{name: "double slash", method: http.MethodGet, uri: "/svc//api/v1/crl/a"},
		{name: "double slash prefix", method: http.MethodGet, uri: "//svc/.well-known/jwks.json"},
		{name: "ui file", ui: true, method: http.MethodGet, uri: "/index.html", public: true},
		{name: "ui api", ui: true, method: http.MethodGet, uri: "/api/v1/devices"},
		{name: "ui api with public query", ui: true, method: http.MethodGet, uri: "/api/v1/devices?x=/index.html"},
		{name: "ui apix", ui: true, method: http.MethodGet, uri: "/apix/a", public: true},
		{name: "ui encoded dot segments", ui: true, method: http.MethodGet, uri: "/x/%2e%2e/api/v1/devices"},
		{name: "ui dot segments", ui: true, method: http.MethodGet, uri: "/x/../api/v1/devices"},
		{name: "invalid uri", method: http.MethodGet, uri: "%zz"},
		{name: "asterisk", method: http.MethodGet, uri: "*"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			interceptor := auth
			if tt.ui {
				interceptor = uiAuth
			}
			_, err := interceptor(pkgHttpJwt.CtxWithToken(context.Background(), "token"), tt.method, tt.uri)
			if tt.public {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}
