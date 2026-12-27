package grpc

import (
	"context"
	"testing"
	"time"

	oauthsigner "github.com/plgd-dev/hub/v2/m2m-oauth-server/oauthSigner"
	"github.com/plgd-dev/hub/v2/m2m-oauth-server/pb"
	"github.com/plgd-dev/hub/v2/m2m-oauth-server/uri"
	"github.com/stretchr/testify/require"
)

func TestGetExpirationTime(t *testing.T) {
	now := time.Now()
	type args struct {
		clientCfg *oauthsigner.Client
		tokenReq  tokenRequest
	}
	tests := []struct {
		name string
		args args
		want time.Time
	}{
		{
			name: "client access token lifetime = 0h, token expiration = now + 1h",
			args: args{
				clientCfg: &oauthsigner.Client{
					AccessTokenLifetime: 0,
				},
				tokenReq: tokenRequest{
					CreateTokenRequest: &pb.CreateTokenRequest{
						Expiration: now.Unix() + int64(time.Hour.Seconds()),
					},
					issuedAt: now,
				},
			},
			want: now.Add(time.Hour),
		},
		{
			name: "client access token lifetime = 1h, token expiration = 0",
			args: args{
				clientCfg: &oauthsigner.Client{
					AccessTokenLifetime: time.Hour,
				},
				tokenReq: tokenRequest{
					CreateTokenRequest: &pb.CreateTokenRequest{},
					issuedAt:           now,
				},
			},
			want: now.Add(time.Hour),
		},
		{
			name: "client access token lifetime = 1h, token expiration = now + 1h",
			args: args{
				clientCfg: &oauthsigner.Client{
					AccessTokenLifetime: time.Hour,
				},
				tokenReq: tokenRequest{
					CreateTokenRequest: &pb.CreateTokenRequest{
						Expiration: now.Unix() + int64(time.Hour.Seconds()),
					},
					issuedAt: now,
				},
			},
			want: now.Add(time.Hour),
		},
		{
			name: "client access token lifetime = 1h, token expiration = now + 2h",
			args: args{
				clientCfg: &oauthsigner.Client{
					AccessTokenLifetime: time.Hour,
				},
				tokenReq: tokenRequest{
					CreateTokenRequest: &pb.CreateTokenRequest{
						Expiration: now.Unix() + int64(time.Hour.Seconds()*2),
					},
					issuedAt: now,
				},
			},
			want: now.Add(time.Hour),
		},
		{
			name: "client access token lifetime = 0h, token expiration = now - 2h",
			args: args{
				clientCfg: &oauthsigner.Client{},
				tokenReq: tokenRequest{
					CreateTokenRequest: &pb.CreateTokenRequest{
						Expiration: now.Unix() - int64(time.Hour.Seconds()*2),
					},
					issuedAt: now,
				},
			},
			want: time.Time{},
		},
		{
			name: "client access token lifetime = 0h, token expiration = 0",
			args: args{
				clientCfg: &oauthsigner.Client{},
				tokenReq: tokenRequest{
					CreateTokenRequest: &pb.CreateTokenRequest{},
					issuedAt:           now,
				},
			},
			want: time.Time{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getExpirationTime(tt.args.clientCfg, tt.args.tokenReq)
			require.Equal(t, tt.want.Unix(), got.Unix())
		})
	}
}

func TestValidateClientCredentials(t *testing.T) {
	secretClient := &oauthsigner.Client{
		ID:     "secretClient",
		Owner:  "owner",
		Secret: "secret",
	}
	jwtClient := &oauthsigner.Client{
		ID:    "jwtClient",
		Owner: "owner",
		JWTPrivateKey: oauthsigner.PrivateKeyJWTConfig{
			Enabled: true,
		},
	}
	tests := []struct {
		name    string
		client  *oauthsigner.Client
		req     *pb.CreateTokenRequest
		wantErr bool
	}{
		{
			name:   "secret - valid",
			client: secretClient,
			req:    &pb.CreateTokenRequest{ClientId: secretClient.ID, ClientSecret: "secret"},
		},
		{
			name:    "secret - invalid",
			client:  secretClient,
			req:     &pb.CreateTokenRequest{ClientId: secretClient.ID, ClientSecret: "invalid"},
			wantErr: true,
		},
		{
			name:    "secret - missing",
			client:  secretClient,
			req:     &pb.CreateTokenRequest{ClientId: secretClient.ID},
			wantErr: true,
		},
		{
			name:    "secret - with client assertion",
			client:  secretClient,
			req:     &pb.CreateTokenRequest{ClientId: secretClient.ID, ClientSecret: "secret", ClientAssertion: "assertion", ClientAssertionType: uri.ClientAssertionTypeJWT},
			wantErr: true,
		},
		{
			name:    "jwt - missing client assertion",
			client:  jwtClient,
			req:     &pb.CreateTokenRequest{ClientId: jwtClient.ID},
			wantErr: true,
		},
		{
			name:    "jwt - missing client assertion type",
			client:  jwtClient,
			req:     &pb.CreateTokenRequest{ClientId: jwtClient.ID, ClientAssertion: "assertion"},
			wantErr: true,
		},
		{
			name:    "jwt - invalid client assertion type",
			client:  jwtClient,
			req:     &pb.CreateTokenRequest{ClientId: jwtClient.ID, ClientAssertion: "assertion", ClientAssertionType: "invalid"},
			wantErr: true,
		},
		{
			name:    "jwt - missing client assertion with type",
			client:  jwtClient,
			req:     &pb.CreateTokenRequest{ClientId: jwtClient.ID, ClientAssertionType: uri.ClientAssertionTypeJWT},
			wantErr: true,
		},
		{
			name:    "jwt - secret instead of client assertion",
			client:  jwtClient,
			req:     &pb.CreateTokenRequest{ClientId: jwtClient.ID, ClientSecret: "secret"},
			wantErr: true,
		},
		{
			name:   "jwt - client assertion present",
			client: jwtClient,
			req:    &pb.CreateTokenRequest{ClientId: jwtClient.ID, ClientAssertion: "assertion", ClientAssertionType: uri.ClientAssertionTypeJWT},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokenReq := &tokenRequest{CreateTokenRequest: tt.req}
			err := validateClient(tt.client, tokenReq)
			if err == nil {
				err = validateClientAssertionType(tt.client, tokenReq)
			}
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestValidateClientAssertionRequired(t *testing.T) {
	s := &M2MOAuthServiceServer{}
	jwtClient := &oauthsigner.Client{
		ID: "jwtClient",
		JWTPrivateKey: oauthsigner.PrivateKeyJWTConfig{
			Enabled: true,
		},
	}
	err := s.validateClientAssertion(context.Background(), jwtClient, &tokenRequest{CreateTokenRequest: &pb.CreateTokenRequest{ClientId: jwtClient.ID}})
	require.Error(t, err)

	secretClient := &oauthsigner.Client{ID: "secretClient", Secret: "secret"}
	err = s.validateClientAssertion(context.Background(), secretClient, &tokenRequest{CreateTokenRequest: &pb.CreateTokenRequest{ClientId: secretClient.ID}})
	require.NoError(t, err)
}
