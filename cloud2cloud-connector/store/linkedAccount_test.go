package store_test

import (
	"fmt"
	"testing"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2/oauth"
	"github.com/stretchr/testify/require"
)

func TestFormatHidesSecrets(t *testing.T) {
	linkedAccount := store.LinkedAccount{
		ID:            "account",
		LinkedCloudID: "cloud",
		UserID:        "user",
		Data: store.MakeLinkedAccountData(
			oauth2.Token{AccessToken: "ORIGIN-ACCESS", RefreshToken: "ORIGIN-REFRESH"},
			oauth2.Token{AccessToken: "TARGET-ACCESS", RefreshToken: "TARGET-REFRESH"},
		),
	}
	linkedCloud := store.LinkedCloud{
		ID:    "cloud",
		OAuth: oauth.Config{ClientID: "client", ClientSecret: "CLIENT-SECRET"},
	}
	values := []interface{}{linkedAccount, &linkedAccount, linkedAccount.Data, linkedCloud, &linkedCloud, []store.LinkedAccount{linkedAccount}}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, v := range values {
			out := fmt.Sprintf(format, v)
			for _, secret := range []string{"ORIGIN-ACCESS", "ORIGIN-REFRESH", "TARGET-ACCESS", "TARGET-REFRESH", "CLIENT-SECRET"} {
				require.NotContains(t, out, secret, format)
			}
		}
	}
	require.Contains(t, fmt.Sprintf("%v", linkedAccount), "account")
	require.Empty(t, linkedCloud.WithoutSecrets().OAuth.ClientSecret)
	require.Equal(t, "CLIENT-SECRET", linkedCloud.OAuth.ClientSecret)
}
