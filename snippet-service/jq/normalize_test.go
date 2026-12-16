package jq

import (
	"math"
	"math/big"
	"testing"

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
	out := normalizeNumbers(in)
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
	got, err := EvalJQCondition(".value == 42 and .big > 0", map[string]any{"value": uint16(42), "big": uint64(math.MaxUint64)})
	require.NoError(t, err)
	require.True(t, got)
}
