package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateDeviceSubscription(t *testing.T) {
	tests := []struct {
		name     string
		deviceID string
		owner    string
		wantErr  bool
	}{
		{name: "valid", deviceID: "11111111-1111-4111-8111-111111111111", owner: "user"},
		{name: "uppercase", deviceID: "AAAAAAAA-1111-4111-8111-111111111111", owner: "user"},
		{name: "wildcard device", deviceID: "*", owner: "user", wantErr: true},
		{name: "full wildcard device", deviceID: ">", owner: "user", wantErr: true},
		{name: "subject separator", deviceID: "11111111-1111-4111-8111-111111111111.>", owner: "user", wantErr: true},
		{name: "nil uuid", deviceID: "00000000-0000-0000-0000-000000000000", owner: "user", wantErr: true},
		{name: "urn uuid", deviceID: "urn:uuid:11111111-1111-4111-8111-111111111111", owner: "user", wantErr: true},
		{name: "empty device", deviceID: "", owner: "user", wantErr: true},
		{name: "wildcard owner", deviceID: "11111111-1111-4111-8111-111111111111", owner: "*", wantErr: true},
		{name: "empty owner", deviceID: "11111111-1111-4111-8111-111111111111", owner: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateDeviceSubscription(tt.deviceID, tt.owner)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDevicesSubscriptionAddRejectsInvalidDevice(t *testing.T) {
	// the subscriber is nil, so the test panics if a subscription is created
	c := NewDevicesSubscription(context.Background(), tokensRefresher{}, nil, nil, nil, 0)
	for _, deviceID := range []string{"*", ">", "not-uuid"} {
		err := c.Add(context.Background(), deviceID, newTestLinkedAccount("account", "user"), newTestLinkedCloud("cloud", ""))
		require.Error(t, err)
	}
	err := c.Add(context.Background(), "11111111-1111-4111-8111-111111111111", newTestLinkedAccount("account", "*"), newTestLinkedCloud("cloud", ""))
	require.Error(t, err)
}
