package jq

import (
	"context"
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
// are encoded to base64 and times to RFC 3339 strings in UTC. A value of another type (e.g. an unknown CBOR tag) or a
// map key of another type returns an error, so the whole input is rejected: a condition cannot match content which it
// cannot see.
// The input is not modified.
func normalize(v any) (any, error) {
	return normalizeContext(context.Background(), v)
}

// normalizeCheckInterval is the number of values normalized between the checks of the context.
const normalizeCheckInterval = 1024

type normalizer struct {
	count int
}

// normalizeContext is normalize that stops with the error of the context when the context is done.
func normalizeContext(ctx context.Context, v any) (any, error) {
	var n normalizer
	return n.normalize(ctx, v)
}

func (n *normalizer) normalize(ctx context.Context, v any) (any, error) {
	n.count++
	if n.count%normalizeCheckInterval == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	switch v := v.(type) {
	case nil, bool, string, int, float64:
		return v, nil
	case map[string]any:
		return n.normalizeStringMap(ctx, v)
	case map[any]any:
		return n.normalizeMap(ctx, v)
	case []any:
		return n.normalizeSlice(ctx, v)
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
		// the encoding of a large value is not interrupted, so the context is checked before it
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return base64.StdEncoding.EncodeToString(v), nil
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano), nil
	default:
		// gojq cannot interpret the value; it is not replaced (e.g. by null), so a condition cannot match a value which
		// it cannot see
		return nil, fmt.Errorf("unsupported value type %T", v)
	}
}

func (n *normalizer) normalizeStringMap(ctx context.Context, v map[string]any) (map[string]any, error) {
	m := make(map[string]any, len(v))
	for k, e := range v {
		ne, err := n.normalize(ctx, e)
		if err != nil {
			return nil, fmt.Errorf("[%q]: %w", k, err)
		}
		m[k] = ne
	}
	return m, nil
}

func (n *normalizer) normalizeSlice(ctx context.Context, v []any) ([]any, error) {
	s := make([]any, len(v))
	for i, e := range v {
		ne, err := n.normalize(ctx, e)
		if err != nil {
			return nil, fmt.Errorf("[%v]: %w", i, err)
		}
		s[i] = ne
	}
	return s, nil
}

func (n *normalizer) normalizeMap(ctx context.Context, v map[any]any) (map[string]any, error) {
	m := make(map[string]any, len(v))
	for k, e := range v {
		key, err := normalizeKey(k)
		if err != nil {
			return nil, err
		}
		if _, ok := m[key]; ok {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		ne, err := n.normalize(ctx, e)
		if err != nil {
			return nil, fmt.Errorf("[%q]: %w", key, err)
		}
		m[key] = ne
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
