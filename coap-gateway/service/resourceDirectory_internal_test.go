//go:build test
// +build test

package service

import (
	"bytes"
	"testing"

	"github.com/plgd-dev/device/v2/schema"
	"github.com/plgd-dev/hub/v2/coap-gateway/resource"
	"github.com/plgd-dev/kit/v2/codec/cbor"
	"github.com/stretchr/testify/require"
)

func TestParsePublishedResources(t *testing.T) {
	const sessionDeviceID = "session-device"
	encode := func(t *testing.T, v interface{}) *bytes.Reader {
		data, err := cbor.Encode(v)
		require.NoError(t, err)
		return bytes.NewReader(data)
	}
	tests := []struct {
		name     string
		body     interface{}
		wantErr  bool
		wantLink schema.ResourceLink
	}{
		{
			name: "valid",
			body: map[string]interface{}{
				"di":    sessionDeviceID,
				"links": []map[string]interface{}{{"href": "/a"}},
				"ttl":   0,
			},
			wantLink: schema.ResourceLink{
				DeviceID:   sessionDeviceID,
				Href:       "/a",
				InstanceID: resource.GetInstanceID("/a"),
			},
		},
		{
			name: "link deviceID is replaced by session deviceID",
			body: map[string]interface{}{
				"di":    sessionDeviceID,
				"links": []map[string]interface{}{{"di": "other-device", "href": "/a"}},
				"ttl":   0,
			},
			wantLink: schema.ResourceLink{
				DeviceID:   sessionDeviceID,
				Href:       "/a",
				InstanceID: resource.GetInstanceID("/a"),
			},
		},
		{
			name: "deviceID of other device",
			body: map[string]interface{}{
				"di":    "other-device",
				"links": []map[string]interface{}{{"href": "/a"}},
				"ttl":   0,
			},
			wantErr: true,
		},
		{
			name: "missing deviceID",
			body: map[string]interface{}{
				"links": []map[string]interface{}{{"href": "/a"}},
				"ttl":   0,
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := parsePublishedResources(encode(t, tt.body), sessionDeviceID)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, sessionDeviceID, w.DeviceID)
			require.Len(t, w.Links, 1)
			require.Equal(t, tt.wantLink.DeviceID, w.Links[0].DeviceID)
			require.Equal(t, tt.wantLink.Href, w.Links[0].Href)
			require.Equal(t, tt.wantLink.InstanceID, w.Links[0].InstanceID)
		})
	}
}

func TestParseUnpublishQueryString(t *testing.T) {
	tests := []struct {
		name        string
		queries     []string
		expectedID  string
		expectedIns []int64
		wantErr     bool
	}{
		{
			name:        "ValidQueries",
			queries:     []string{"di=device1", "ins=1", "ins=2"},
			expectedID:  "device1",
			expectedIns: []int64{1, 2},
		},
		{
			name:        "MultipleInsInOneQuery",
			queries:     []string{"di=device1&ins=1&ins=2"},
			expectedID:  "device1",
			expectedIns: []int64{1, 2},
		},
		{
			name:    "InvalidIns",
			queries: []string{"di=device1", "ins=abc"},
			wantErr: true,
		},
		{
			name:        "One of the queries is invalid",
			queries:     []string{"di=device1", "ins=1", "invalid_query"},
			expectedID:  "device1",
			expectedIns: []int64{1},
		},
		{
			name:    "MultipleDeviceIDs",
			queries: []string{"di=device1&di=device2"},
			wantErr: true,
		},
		{
			name:    "DeviceIDandInsAreNotSet",
			queries: []string{"invalidQuery=123"},
			wantErr: true,
		},
		{
			name:    "EmptyQueries",
			queries: []string{},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			deviceID, instanceIDs, err := parseUnpublishQueryString(test.queries)
			if test.wantErr {
				require.Error(t, err)
				return
			}
			require.Equal(t, test.expectedID, deviceID)
			require.Equal(t, test.expectedIns, instanceIDs)
		})
	}
}
