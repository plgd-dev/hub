package jq

import (
	"context"
	"errors"
	"fmt"

	"github.com/itchyny/gojq"
)

// MaxExpressionLength is the maximal length in bytes of a jq expression accepted by Validate.
const MaxExpressionLength = 4096

// Validate checks that the jq expression is not too long and that it can be parsed and compiled.
//
// The length is checked only when a condition is created or updated; a stored expression is evaluated regardless
// of its length, the evaluation is bounded by its deadline.
func Validate(jq string) error {
	if len(jq) > MaxExpressionLength {
		return fmt.Errorf("jq query is too long (%v bytes > %v bytes)", len(jq), MaxExpressionLength)
	}
	_, err := compile(jq)
	return err
}

func compile(jq string) (*gojq.Code, error) {
	q, err := gojq.Parse(jq)
	if err != nil {
		return nil, fmt.Errorf("cannot parse jq query(%v): %w", jq, err)
	}
	code, err := gojq.Compile(q)
	if err != nil {
		return nil, fmt.Errorf("cannot compile jq query(%v): %w", jq, err)
	}
	return code, nil
}

// ErrInvalidInput is returned when the value cannot be converted to the input of a jq expression (e.g. a value of an
// unsupported type or duplicate keys), so the condition can be neither matched nor rejected.
var ErrInvalidInput = errors.New("invalid input")

// EvalJQCondition evaluates the jq expression on the value and returns its first result, which must be a boolean.
//
// The evaluation is stopped when the context is done, so callers should set a deadline. The value is converted
// to the types supported by gojq; if the value cannot be converted, an error which is ErrInvalidInput is returned.
func EvalJQCondition(ctx context.Context, jq string, v any) (result bool, err error) {
	defer func() {
		// gojq panics on values of unsupported types, the evaluation must not crash the service
		if r := recover(); r != nil {
			result = false
			err = fmt.Errorf("jq query(%v) panicked: %v", jq, r)
		}
	}()
	if err = ctx.Err(); err != nil {
		return false, err
	}
	code, err := compile(jq)
	if err != nil {
		return false, err
	}
	input, err := normalizeContext(ctx, v)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false, fmt.Errorf("cannot prepare input of jq query(%v): %w", jq, err)
		}
		return false, fmt.Errorf("%w of jq query(%v): %w", ErrInvalidInput, jq, err)
	}
	iter := code.RunWithContext(ctx, input)
	val, ok := iter.Next()
	if !ok {
		return false, fmt.Errorf("jq query(%v) returned no result", jq)
	}
	if errV, ok := val.(error); ok {
		return false, fmt.Errorf("jq query(%v) failed: %w", jq, errV)
	}
	if b, ok := val.(bool); ok {
		return b, nil
	}
	return false, fmt.Errorf("invalid jq result: %v", val)
}
