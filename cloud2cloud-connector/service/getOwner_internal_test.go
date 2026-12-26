package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

const testOwnerTokenSecret = "key"

// hmacOwnerValidator verifies the signature of the test tokens.
type hmacOwnerValidator struct{}

func (hmacOwnerValidator) ParseWithClaims(_ context.Context, token string, claims jwt.Claims) error {
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (interface{}, error) {
		return []byte(testOwnerTokenSecret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	return err
}

func TestGetOwner(t *testing.T) {
	const ownerClaim = "https://plgd.dev/owner"
	sign := func(claims jwt.MapClaims, secret string) string {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
		require.NoError(t, err)
		return token
	}
	tests := []struct {
		name      string
		validator *hmacOwnerValidator
		auth      string
		want      string
		wantErr   bool
	}{
		{name: "owner", validator: &hmacOwnerValidator{}, auth: "bearer " + sign(jwt.MapClaims{ownerClaim: "owner"}, testOwnerTokenSecret), want: "owner"},
		{name: "forged signature", validator: &hmacOwnerValidator{}, auth: "bearer " + sign(jwt.MapClaims{ownerClaim: "admin"}, "other"), wantErr: true},
		{name: "missing owner claim", validator: &hmacOwnerValidator{}, auth: "bearer " + sign(jwt.MapClaims{"sub": "1"}, testOwnerTokenSecret), wantErr: true},
		{name: "missing token", validator: &hmacOwnerValidator{}, wantErr: true},
		{name: "no validator", auth: "bearer " + sign(jwt.MapClaims{ownerClaim: "owner"}, testOwnerTokenSecret), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rh := &RequestHandler{ownerClaim: ownerClaim}
			if tt.validator != nil {
				rh.validator = tt.validator
			}
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/clouds", nil)
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			owner, err := rh.getOwner(req)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, owner)
		})
	}
}
