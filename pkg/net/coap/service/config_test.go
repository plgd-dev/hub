package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestConfigMaxPendingHandshakes(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want *uint32
	}{
		{name: "not set keeps the go-coap default", yaml: "address: localhost:5684\n"},
		{name: "zero disables the limit", yaml: "maxPendingHandshakes: 0\n", want: new(uint32(0))},
		{name: "limit", yaml: "maxPendingHandshakes: 10\n", want: new(uint32(10))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg Config
			require.NoError(t, yaml.Unmarshal([]byte(tt.yaml), &cfg))
			require.Equal(t, tt.want, cfg.MaxPendingHandshakes)
		})
	}
}
