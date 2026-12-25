package jq

import (
	"context"
	"fmt"

	"github.com/itchyny/gojq"
)

// MaxExpressionLength is the maximal length of a jq expression accepted by Validate.
const MaxExpressionLength = 4096

// Validate checks that the jq expression is not too long and that it can be parsed and compiled.
func Validate(jq string) error {
	_, err := compile(jq)
	return err
}

func compile(jq string) (*gojq.Code, error) {
	if len(jq) > MaxExpressionLength {
		return nil, fmt.Errorf("jq query is too long (%v > %v)", len(jq), MaxExpressionLength)
	}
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

// EvalJQCondition evaluates the jq expression on the value and returns its first result, which must be a boolean.
//
// The evaluation is stopped when the context is done, so callers should set a deadline. The value is converted
// to the types supported by gojq and an error is returned for a value that cannot be converted.
func EvalJQCondition(ctx context.Context, jq string, v any) (result bool, err error) {
	defer func() {
		// gojq panics on values of unsupported types, the evaluation must not crash the service
		if r := recover(); r != nil {
			result = false
			err = fmt.Errorf("jq query(%v) panicked: %v", jq, r)
		}
	}()
	code, err := compile(jq)
	if err != nil {
		return false, err
	}
	input, err := normalize(v)
	if err != nil {
		return false, fmt.Errorf("invalid input of jq query(%v): %w", jq, err)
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
