package cqldb

import (
	"testing"

	"github.com/plgd-dev/hub/v2/certificate-authority/store"
	"github.com/stretchr/testify/require"
)

func TestPrimaryKeysValuesUnique(t *testing.T) {
	tests := []struct {
		name string
		p    primaryKeysValues
		want primaryKeysValues
	}{
		{
			name: "no duplicates",
			p: primaryKeysValues{
				{id: "1"},
				{id: "2"},
				{id: "3"},
			},
			want: primaryKeysValues{
				{id: "1"},
				{id: "2"},
				{id: "3"},
			},
		},
		{
			name: "one duplicate",
			p: primaryKeysValues{
				{id: "1"},
				{id: "2"},
				{id: "3"},
				{id: "2"},
			},
			want: primaryKeysValues{
				{id: "1"},
				{id: "2"},
				{id: "3"},
			},
		},
		{
			name: "multiple duplicates",
			p: primaryKeysValues{
				{id: "1"},
				{id: "2"},
				{id: "3"},
				{id: "4"},
				{id: "3"},
				{id: "2"},
				{id: "3"},
			},
			want: primaryKeysValues{
				{id: "1"},
				{id: "2"},
				{id: "3"},
				{id: "4"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.p.unique()
			require.Equal(t, tt.want, got)
		})
	}
}

func TestToSigningRecordsQueryFilter(t *testing.T) {
	const deviceID = "9d017fad-2961-4fcc-94a9-1e1291a88ffc"
	tests := []struct {
		name           string
		owner          string
		query          *store.SigningRecordsQuery
		allowFiltering bool
		want           []string
	}{
		{
			name:  "owner",
			owner: "owner",
			want:  []string{"owner='owner'"},
		},
		{
			name:           "deviceID of owner",
			owner:          "owner",
			query:          &store.SigningRecordsQuery{DeviceIdFilter: []string{deviceID}},
			allowFiltering: true,
			want:           []string{"owner='owner' AND deviceid IN (" + deviceID + ") ALLOW FILTERING"},
		},
		{
			name:           "deviceID of all owners",
			query:          &store.SigningRecordsQuery{DeviceIdFilter: []string{deviceID}},
			allowFiltering: true,
			want:           []string{"deviceid IN (" + deviceID + ") ALLOW FILTERING"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := toSigningRecordsQueryFilter(tt.owner, tt.query, tt.allowFiltering)
			require.Equal(t, tt.want, got)
		})
	}
}
