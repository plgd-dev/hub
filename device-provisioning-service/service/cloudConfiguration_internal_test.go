package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCloudEndpointsDeduplicate(t *testing.T) {
	tests := []struct {
		name string
		e    cloudEndpoints
		want cloudEndpoints
	}{
		{
			name: "empty",
		},
		{
			name: "duplicates",
			e: cloudEndpoints{
				{ID: "a", URI: "coaps+tcp://1"},
				{ID: "a", URI: "coaps+tcp://2"},
				{ID: "a", URI: "coaps+tcp://1"},
				{ID: "b", URI: "coaps+tcp://1"},
			},
			want: cloudEndpoints{
				{ID: "a", URI: "coaps+tcp://1"},
				{ID: "a", URI: "coaps+tcp://2"},
				{ID: "b", URI: "coaps+tcp://1"},
			},
		},
		{
			name: "concatenation of ID and URI is not a duplicate",
			e: cloudEndpoints{
				{ID: "ab", URI: "c"},
				{ID: "a", URI: "bc"},
			},
			want: cloudEndpoints{
				{ID: "ab", URI: "c"},
				{ID: "a", URI: "bc"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.e.Deduplicate())
		})
	}
}
