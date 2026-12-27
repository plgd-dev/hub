package jq

import (
	"context"
	"math"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNormalizeNumbers(t *testing.T) {
	in := map[string]any{
		"int8":    int8(-8),
		"int16":   int16(16),
		"int32":   int32(-32),
		"int64":   int64(64),
		"uint":    uint(1),
		"uint8":   uint8(8),
		"uint16":  uint16(16),
		"uint32":  uint32(32),
		"uint64":  uint64(64),
		"bigUint": uint64(math.MaxUint64),
		"float32": float32(1.5),
		"string":  "text",
		"slice":   []any{int16(1), map[string]any{"v": uint8(2)}},
	}
	out, err := normalize(in)
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"int8":    -8,
		"int16":   16,
		"int32":   -32,
		"int64":   64,
		"uint":    1,
		"uint8":   8,
		"uint16":  16,
		"uint32":  32,
		"uint64":  64,
		"bigUint": new(big.Int).SetUint64(math.MaxUint64),
		"float32": 1.5,
		"string":  "text",
		"slice":   []any{1, map[string]any{"v": 2}},
	}, out)
	// the input is not modified
	require.Equal(t, int8(-8), in["int8"])
}

func TestEvalJQConditionNormalizesNumbers(t *testing.T) {
	got, err := EvalJQCondition(context.Background(), ".value == 42 and .big > 0", map[string]any{"value": uint16(42), "big": uint64(math.MaxUint64)})
	require.NoError(t, err)
	require.True(t, got)
}

func TestNormalize(t *testing.T) {
	tm := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	tests := []struct {
		name    string
		in      any
		want    any
		wantErr bool
	}{
		{name: "nil", in: nil, want: nil},
		{name: "bool", in: true, want: true},
		{name: "nested map", in: map[string]any{"n": map[any]any{"x": uint64(1)}}, want: map[string]any{"n": map[string]any{"x": 1}}},
		{name: "integer keys", in: map[any]any{uint64(1): int64(-1), int8(-2): "a"}, want: map[string]any{"1": -1, "-2": "a"}},
		{name: "duplicate keys", in: map[any]any{uint64(1): 1, "1": 2}, wantErr: true},
		{name: "unsupported key", in: map[any]any{true: 1}, wantErr: true},
		{name: "bytes", in: []any{[]byte{1, 2}}, want: []any{"AQI="}},
		{name: "time", in: map[string]any{"t": tm}, want: map[string]any{"t": "2026-01-02T03:04:05.000000006Z"}},
		{name: "big.Int", in: *big.NewInt(5), want: 5},
		{name: "big *big.Int", in: new(big.Int).Lsh(big.NewInt(1), 70), want: new(big.Int).Lsh(big.NewInt(1), 70)},
		{name: "nil *big.Int", in: (*big.Int)(nil), want: nil},
		{name: "unsupported", in: map[string]any{"a": []any{struct{}{}}, "b": 1}, want: map[string]any{"a": []any{nil}, "b": 1}},
		{name: "unsupported slice type", in: []string{"a"}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalize(tt.in)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestNormalizeContextDone(t *testing.T) {
	in := make([]any, 4*normalizeCheckInterval)
	for i := range in {
		in[i] = map[any]any{1: i}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := normalizeContext(ctx, in)
	require.ErrorIs(t, err, context.Canceled)

	out, err := normalizeContext(context.Background(), in)
	require.NoError(t, err)
	require.Len(t, out, len(in))
}
