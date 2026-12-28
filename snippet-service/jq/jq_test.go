package jq_test

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"github.com/plgd-dev/hub/v2/snippet-service/jq"
	hubTest "github.com/plgd-dev/hub/v2/test"
	"github.com/plgd-dev/kit/v2/codec/json"
	"github.com/stretchr/testify/require"
)

func decodeHex(t *testing.T, s string) []byte {
	data, err := hex.DecodeString(s)
	require.NoError(t, err)
	return data
}

func TestEvalJQCondition(t *testing.T) {
	tests := []struct {
		name    string
		jq      string
		content *commands.Content
		wantErr bool
		want    bool
	}{
		{
			name: "invalid jq",
			jq:   "][",
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data: hubTest.EncodeToCbor(t, map[string]interface{}{
					"value": 42,
				}),
			},
			wantErr: true,
		},
		{
			name: "invalid jq returned type", // we expect a boolean
			jq:   ".",
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data: hubTest.EncodeToCbor(t, map[string]interface{}{
					"value": 42,
				}),
			},
			wantErr: true,
		},
		{
			name: "nonexisting attribute",
			jq:   ".nonexisting == 42",
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data: hubTest.EncodeToCbor(t, map[string]interface{}{
					"value": 42,
				}),
			},
			want: false,
		},
		{
			name: "int",
			jq:   ". == 42",
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        hubTest.EncodeToCbor(t, 42),
			},
			want: true,
		},
		{
			name: "string",
			jq:   ". == \"leet\"",
			content: &commands.Content{
				ContentType: message.AppJSON.String(),
				Data: func() []byte {
					data, err := json.Encode("leet")
					require.NoError(t, err)
					return data
				}(),
			},
			want: true,
		},
		{
			name: "array",
			jq:   ". == [1, 2, 3]",
			content: &commands.Content{
				ContentType: message.AppJSON.String(),
				Data: func() []byte {
					data, err := json.Encode([]int{1, 2, 3})
					require.NoError(t, err)
					return data
				}(),
			},
			want: true,
		},
		{
			name: "object",
			jq:   ".a == 42 and .b == \"leet\" and .c[1] == 2",
			content: &commands.Content{
				ContentType: message.AppJSON.String(),
				Data: func() []byte {
					data, err := json.Encode(map[string]any{
						"a": 42,
						"b": "leet",
						"c": []int{1, 2, 3},
					})
					require.NoError(t, err)
					return data
				}(),
			},
			want: true,
		},
		{
			name: "nested cbor object",
			jq:   `.n | type == "object"`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ea1617801"),
			},
			want: true,
		},
		{
			name: "nested cbor object tostring",
			jq:   `(.n | tostring) == "{\"x\":1}"`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ea1617801"),
			},
			want: true,
		},
		{
			name: "nested cbor value",
			jq:   `.n.x == 1`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ea1617801"),
			},
			want: true,
		},
		{
			name: "nested cbor array of objects",
			jq:   `.n[0].x == 1 and (.n[0] | type) == "object"`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616e81a1617801"),
			},
			want: true,
		},
		{
			name: "cbor byte string",
			jq:   `.b | type == "string" and . == "AQI="`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a16162420102"),
			},
			want: true,
		},
		{
			name: "nested cbor byte string",
			jq:   `.n.b == "AQI="`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ea16162420102"),
			},
			want: true,
		},
		{
			name: "cbor epoch time",
			jq:   `.t == "1970-01-01T00:00:00Z"`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a16174c100"),
			},
			want: true,
		},
		{
			name: "cbor bignum",
			jq:   `.n == 18446744073709551616`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ec249010000000000000000"),
			},
			want: true,
		},
		{
			name: "cbor small bignum",
			jq:   `.n == 1`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ec24101"),
			},
			want: true,
		},
		{
			name: "cbor integer keys",
			jq:   `.["1"] == 2`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a10102"),
			},
			want: true,
		},
		{
			name: "cbor unknown tag",
			jq:   `.n == null`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ed86400"),
			},
			wantErr: true,
		},
		{
			name: "cbor unknown tag in another field",
			jq:   `.a == 1`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a2616ed86400616101"),
			},
			wantErr: true,
		},
		{
			name: "cbor simple value",
			jq:   `.n == null`,
			content: &commands.Content{
				ContentType: message.AppOcfCbor.String(),
				Data:        decodeHex(t, "a1616ef0"),
			},
			wantErr: true,
		},
		{
			name: "nested json object",
			jq:   `.n | type == "object" and .x == 1`,
			content: &commands.Content{
				ContentType: message.AppJSON.String(),
				Data:        []byte(`{"n":{"x":1}}`),
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var json any
			var jsonMap map[string]any
			err := commands.DecodeContent(tt.content, &jsonMap)
			if err == nil {
				json = jsonMap
			} else {
				err = commands.DecodeContent(tt.content, &json)
			}
			require.NoError(t, err)
			got, err := jq.EvalJQCondition(context.Background(), tt.jq, json)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestEvalJQConditionLimits(t *testing.T) {
	tests := []struct {
		name string
		jq   string
	}{
		{name: "infinite loop", jq: `last(range(infinite)) == 1`},
		{name: "infinite array", jq: `[range(infinite)] | length == 1`},
		{name: "infinite recursion", jq: `def f: f; f`},
		{name: "repeat", jq: `last(repeat(1)) == 1`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err := jq.EvalJQCondition(ctx, tt.jq, map[string]any{"value": 1})
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Less(t, time.Since(start), 2*time.Second)
		})
	}
}

func TestEvalJQConditionStoredLongExpression(t *testing.T) {
	// an expression stored before the length was limited is still evaluated
	expr := `.a == "` + strings.Repeat("a", jq.MaxExpressionLength) + `"`
	require.Error(t, jq.Validate(expr))
	ok, err := jq.EvalJQCondition(context.Background(), expr, map[string]any{"a": strings.Repeat("a", jq.MaxExpressionLength)})
	require.NoError(t, err)
	require.True(t, ok)
}

func TestEvalJQConditionContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := jq.EvalJQCondition(ctx, `.a == 1`, map[string]any{"a": 1})
	require.ErrorIs(t, err, context.Canceled)
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		jq      string
		wantErr bool
	}{
		{name: "valid", jq: `.value == 42`},
		{name: "invalid syntax", jq: `.n == "value`, wantErr: true},
		{name: "undefined function", jq: `jq1`, wantErr: true},
		{name: "too long", jq: `.a == "` + strings.Repeat("a", jq.MaxExpressionLength) + `"`, wantErr: true},
		{name: "max length", jq: `.a == "` + strings.Repeat("a", jq.MaxExpressionLength-8) + `"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := jq.Validate(tt.jq)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfig(t *testing.T) {
	tests := []struct {
		name             string
		cfg              jq.Config
		wantErr          bool
		wantTimeout      time.Duration
		wantEventTimeout time.Duration
	}{
		{name: "defaults", cfg: jq.Config{}, wantTimeout: jq.DefaultTimeout, wantEventTimeout: jq.DefaultEventTimeout},
		{name: "custom", cfg: jq.Config{Timeout: time.Second, EventTimeout: time.Minute}, wantTimeout: time.Second, wantEventTimeout: time.Minute},
		{name: "negative timeout", cfg: jq.Config{Timeout: -1}, wantErr: true},
		{name: "negative event timeout", cfg: jq.Config{EventTimeout: -1}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantTimeout, tt.cfg.GetTimeout())
			require.Equal(t, tt.wantEventTimeout, tt.cfg.GetEventTimeout())
		})
	}
}
