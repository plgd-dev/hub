//go:build test
// +build test

package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	coapCodes "github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	coapService "github.com/plgd-dev/hub/v2/pkg/net/coap/service"
	pkgJwt "github.com/plgd-dev/hub/v2/pkg/security/jwt"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"github.com/plgd-dev/hub/v2/test/config"
	oauthTest "github.com/plgd-dev/hub/v2/test/oauth-server/test"
	oauthUri "github.com/plgd-dev/hub/v2/test/oauth-server/uri"
	"github.com/plgd-dev/hub/v2/test/security"
	"github.com/plgd-dev/kit/v2/codec/cbor"
	"github.com/stretchr/testify/require"
)

func makeConfig() Config {
	var cfg Config
	cfg.APIs.COAP.KeepAlive = new(coapService.KeepAlive)
	cfg.APIs.COAP.KeepAlive.Timeout = time.Second * 20
	cfg.APIs.COAP.Authorization.OwnerClaim = config.OWNER_CLAIM
	cfg.APIs.COAP.Authorization.DeviceIDClaim = oauthUri.DeviceIDClaimKey
	return cfg
}

func TestSignInPostHandlerVerifyToken(t *testing.T) {
	jwks := security.NewTestJwks(t)
	defer jwks.Close()

	cfg := makeConfig()
	service := &Service{
		config:       cfg,
		jwtValidator: oauthTest.GetJWTValidator(jwks.URL()),
	}
	client := newSession(service, nil, "", time.Time{})

	type test struct {
		name    string
		req     CoapSignInReq
		wantErr interface{}
	}

	const userID = "user"
	const deviceID = "device"
	tests := []test{
		{
			name: "invalid token",
			req: CoapSignInReq{
				UserID:      userID,
				AccessToken: "123",
			},
			wantErr: pkgJwt.ErrCannotParseToken,
		},
		{
			name: "missing deviceID claim",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM: userID,
				}),
			},
			wantErr: "access token doesn't contain the required device id claim",
		},
		{
			name: "invalid deviceID claim",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM:        userID,
					oauthUri.DeviceIDClaimKey: 42,
				}),
			},

			wantErr: jwt.ErrInvalidType,
		},
		{
			name: "invalid expiration time claim",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM:         userID,
					oauthUri.DeviceIDClaimKey:  deviceID,
					pkgJwt.ClaimExpirationTime: "invalid",
				}),
			},

			wantErr: jwt.ErrInvalidType,
		},
		{
			name: "non-matching userID",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM:        "non-user",
					oauthUri.DeviceIDClaimKey: deviceID,
				}),
			},
			wantErr: pkgJwt.ErrOwnerClaimInvalid,
		},
		{
			name: "valid",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM:        userID,
					oauthUri.DeviceIDClaimKey: deviceID,
				}),
			},
		},
	}

	for _, tt := range tests {
		tf := func(t *testing.T) {
			dID, validUntil, err := getSignInDataFromClaims(context.Background(), client, tt.req)
			if tt.wantErr == nil {
				require.NoError(t, err)
				require.Equal(t, deviceID, dID)
				require.Zero(t, validUntil)
				return
			}

			require.Error(t, err)
			if expErr, ok := tt.wantErr.(string); ok {
				require.Contains(t, err.Error(), expErr)
				return
			}
			expErr := tt.wantErr.(error)
			require.ErrorIs(t, err, expErr)
			return
		}
		t.Run(tt.name, tf)
	}
}

func TestSignOutPostHandlerVerifyToken(t *testing.T) {
	jwks := security.NewTestJwks(t)
	defer jwks.Close()

	cfg := makeConfig()
	service := &Service{
		config:       cfg,
		jwtValidator: oauthTest.GetJWTValidator(jwks.URL()),
	}
	client := newSession(service, nil, "", time.Time{})

	type test struct {
		name    string
		req     CoapSignInReq
		wantErr interface{}
	}

	const userID = "user"
	const deviceID = "device"
	tests := []test{
		{
			name: "invalid token",
			req: CoapSignInReq{
				UserID:      userID,
				AccessToken: "123",
			},
			wantErr: pkgJwt.ErrCannotParseToken,
		},
		{
			name: "missing deviceID claim",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM: userID,
				}),
			},
			wantErr: "access token doesn't contain the required device id claim",
		},
		{
			name: "invalid deviceID claim",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM:        userID,
					oauthUri.DeviceIDClaimKey: 42,
				}),
			},
			wantErr: jwt.ErrInvalidType,
		},
		{
			name: "non-matching userID",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM:        "non-user",
					oauthUri.DeviceIDClaimKey: deviceID,
				}),
			},
			wantErr: pkgJwt.ErrOwnerClaimInvalid,
		},
		{
			name: "valid",
			req: CoapSignInReq{
				UserID: userID,
				AccessToken: security.CreateJwksToken(t, jwt.MapClaims{
					config.OWNER_CLAIM:        userID,
					oauthUri.DeviceIDClaimKey: userID,
				}),
			},
		},
	}

	for _, tt := range tests {
		tf := func(t *testing.T) {
			dID, err := getSignOutDataFromClaims(context.Background(), client, tt.req)
			if tt.wantErr == nil {
				require.NoError(t, err)
				require.Equal(t, userID, dID)
				return
			}

			require.Error(t, err)
			if expErr, ok := tt.wantErr.(string); ok {
				require.Contains(t, err.Error(), expErr)
				return
			}
			expErr := tt.wantErr.(error)
			require.ErrorIs(t, err, expErr)
			return
		}
		t.Run(tt.name, tf)
	}
}

func TestSignInHandlerWaitsForPreviousRequest(t *testing.T) {
	jwks := security.NewTestJwks(t)
	defer jwks.Close()

	service := &Service{
		config:       makeConfig(),
		jwtValidator: oauthTest.GetJWTValidator(jwks.URL()),
	}

	for _, login := range []bool{true, false} {
		client := newSession(service, nil, "", time.Time{})
		body, err := cbor.Encode(CoapSignInReq{
			DeviceID:    "device",
			UserID:      "user",
			AccessToken: "123",
			Login:       login,
		})
		require.NoError(t, err)
		call := func(ctx context.Context) error {
			msg := pool.NewMessage(ctx)
			msg.SetCode(coapCodes.POST)
			msg.SetBody(bytes.NewReader(body))
			_, err := signInHandler(&mux.Message{Message: msg}, client)
			return err
		}

		// the previous request is still processing
		require.NoError(t, client.signInLock.Acquire(context.Background(), 1))
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*50)
		err = call(ctx)
		cancel()
		require.ErrorIs(t, err, context.DeadlineExceeded)

		done := make(chan error, 1)
		go func() {
			done <- call(context.Background())
		}()
		select {
		case err = <-done:
			require.Fail(t, "request was processed before the previous one finished", "error: %v", err)
		case <-time.After(time.Millisecond * 50):
		}

		// the request continues after the previous one, and it fails on the invalid token
		client.signInLock.Release(1)
		select {
		case err = <-done:
			require.ErrorIs(t, err, pkgJwt.ErrCannotParseToken)
		case <-time.After(time.Second * 10):
			require.Fail(t, "request is blocked")
		}

		// the lock is released also after a failure
		require.True(t, client.signInLock.TryAcquire(1))
	}
}

func TestResolveTwinEnabled(t *testing.T) {
	ctx := context.Background()
	client := newSession(&Service{}, nil, "", time.Time{})
	// unknown setting
	require.True(t, client.resolveTwinEnabled(ctx, nil))

	// a repeated sign in doesn't get the setting from the resource-aggregate, and the device with the disabled twin doesn't
	// have the device observer
	require.False(t, client.resolveTwinEnabled(ctx, &commands.UpdateDeviceMetadataResponse{TwinEnabled: false}))
	require.False(t, client.resolveTwinEnabled(ctx, nil))

	require.True(t, client.resolveTwinEnabled(ctx, &commands.UpdateDeviceMetadataResponse{TwinEnabled: true}))
	require.True(t, client.resolveTwinEnabled(ctx, nil))
}
