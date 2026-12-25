package store

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubscriptionFormatHidesSecrets(t *testing.T) {
	s := Subscription{ID: "id", URL: "https://example.com", AccessToken: "secret-token", SigningSecret: "secret-signing"}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, v := range []any{s, &s, struct{ S Subscription }{S: s}} {
			out := fmt.Sprintf(format, v)
			require.NotContains(t, out, "secret-token", format)
			require.NotContains(t, out, "secret-signing", format)
		}
	}
}
