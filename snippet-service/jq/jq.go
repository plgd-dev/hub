package jq

import (
	"fmt"
	"math"
	"math/big"
	"reflect"

	"github.com/itchyny/gojq"
)

func EvalJQCondition(jq string, v any) (bool, error) {
	q, err := gojq.Parse(jq)
	if err != nil {
		return false, fmt.Errorf("cannot parse jq query(%v): %w", jq, err)
	}
	iter := q.Run(normalizeNumbers(v))
	val, ok := iter.Next()
	if !ok {
		return false, fmt.Errorf("jq query(%v) returned no result", jq)
	}
	if result, ok := val.(bool); ok {
		return result, nil
	}
	return false, fmt.Errorf("invalid jq result: %v", val)
}

// normalizeNumbers converts the numbers of a decoded value to the types gojq
// treats as numbers (int, float64 and *big.Int); gojq does not normalize its
// input since v0.12.18. Maps and slices are copied.
func normalizeNumbers(v any) any {
	switch v := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(v))
		for k, e := range v {
			m[k] = normalizeNumbers(e)
		}
		return m
	case []any:
		s := make([]any, len(v))
		for i, e := range v {
			s[i] = normalizeNumbers(e)
		}
		return s
	case int8, int16, int32, int64:
		return normalizeInt(reflect.ValueOf(v).Int())
	case uint, uint8, uint16, uint32, uint64:
		return normalizeUint(reflect.ValueOf(v).Uint())
	case float32:
		return float64(v)
	default:
		return v
	}
}

func normalizeInt(v int64) any {
	if v < math.MinInt || v > math.MaxInt {
		return big.NewInt(v)
	}
	return int(v)
}

func normalizeUint(v uint64) any {
	if v > math.MaxInt {
		return new(big.Int).SetUint64(v)
	}
	return int(v)
}
