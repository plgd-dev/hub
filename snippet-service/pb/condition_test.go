package pb_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/snippet-service/jq"
	"github.com/plgd-dev/hub/v2/snippet-service/pb"
	"github.com/stretchr/testify/require"
)

func TestConditionValidateJqExpressionFilter(t *testing.T) {
	tests := []struct {
		name    string
		jq      string
		wantErr bool
	}{
		{name: "empty", jq: ""},
		{name: "valid", jq: `.n | type == "object"`},
		{name: "invalid syntax", jq: `.n == "value`, wantErr: true},
		{name: "undefined function", jq: `jq1`, wantErr: true},
		{name: "too long", jq: `.a == "` + strings.Repeat("a", jq.MaxExpressionLength) + `"`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &pb.Condition{
				ConfigurationId:    uuid.NewString(),
				Owner:              "owner",
				JqExpressionFilter: tt.jq,
			}
			err := c.Validate(false)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
