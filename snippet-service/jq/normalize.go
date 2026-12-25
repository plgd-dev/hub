package jq

import (
	"encoding/base64"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"time"
)

// normalize converts a decoded value to the types supported by gojq (nil, bool, int, float64, *big.Int, string,
// []any and map[string]any); gojq panics on other types and does not normalize its input since v0.12.18.
//
// Decoders produce other types for nested content: map[any]any for nested maps, []byte for byte strings,
// time.Time for tagged times and big.Int for bignums. Maps with integer keys get decimal string keys, byte strings
// are encoded to base64 and times to RFC 3339 strings in UTC. Other types return an error.
// The input is not modified.
func normalize(v any) (any, error) {
	switch v := v.(type) {
	case nil, bool, string, int, float64:
		return v, nil
	case map[string]any:
		return normalizeStringMap(v)
	case map[any]any:
		return normalizeMap(v)
	case []any:
		return normalizeSlice(v)
	case int8, int16, int32, int64:
		return normalizeInt(reflect.ValueOf(v).Int()), nil
	case uint, uint8, uint16, uint32, uint64:
		return normalizeUint(reflect.ValueOf(v).Uint()), nil
	case float32:
		return float64(v), nil
	case *big.Int:
		return normalizeBigInt(v), nil
	case big.Int:
		return normalizeBigInt(&v), nil
	case []byte:
		return base64.StdEncoding.EncodeToString(v), nil
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano), nil
	default:
		return nil, fmt.Errorf("unsupported type %T", v)
	}
}

func normalizeStringMap(v map[string]any) (map[string]any, error) {
	m := make(map[string]any, len(v))
	for k, e := range v {
		n, err := normalize(e)
		if err != nil {
			return nil, fmt.Errorf("[%q]: %w", k, err)
		}
		m[k] = n
	}
	return m, nil
}

func normalizeSlice(v []any) ([]any, error) {
	s := make([]any, len(v))
	for i, e := range v {
		n, err := normalize(e)
		if err != nil {
			return nil, fmt.Errorf("[%v]: %w", i, err)
		}
		s[i] = n
	}
	return s, nil
}

func normalizeMap(v map[any]any) (map[string]any, error) {
	m := make(map[string]any, len(v))
	for k, e := range v {
		key, err := normalizeKey(k)
		if err != nil {
			return nil, err
		}
		if _, ok := m[key]; ok {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		n, err := normalize(e)
		if err != nil {
			return nil, fmt.Errorf("[%q]: %w", key, err)
		}
		m[key] = n
	}
	return m, nil
}

func normalizeKey(k any) (string, error) {
	switch k := k.(type) {
	case string:
		return k, nil
	case int, int8, int16, int32, int64:
		return strconv.FormatInt(reflect.ValueOf(k).Int(), 10), nil
	case uint, uint8, uint16, uint32, uint64:
		return strconv.FormatUint(reflect.ValueOf(k).Uint(), 10), nil
	default:
		return "", fmt.Errorf("unsupported key type %T", k)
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

func normalizeBigInt(v *big.Int) any {
	if v == nil {
		return nil
	}
	if v.IsInt64() {
		return normalizeInt(v.Int64())
	}
	return new(big.Int).Set(v)
}
