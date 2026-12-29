package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestSubscribeKeepsPendingSubscriptionWithUnknownID(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantPending bool
	}{
		{
			name:        "accepted with an unreadable ID",
			status:      http.StatusCreated,
			body:        "{",
			wantPending: true,
		},
		{
			name:   "rejected",
			status: http.StatusBadRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			rh := newTestRequestHandler(t)
			rh.subManager.tracerProvider = noop.NewTracerProvider()
			linkedCloud := newTestLinkedCloud("cloud", "creator")
			linkedCloud.Endpoint.URL = srv.URL
			linkedAccount := newTestLinkedAccount("attackerAccount", "attacker")

			err := rh.subManager.SubscribeToDevices(context.Background(), linkedAccount, linkedCloud)
			require.Error(t, err)
			var pending []string
			rh.subManager.cache.Range(func(key string, _ *cache.Element[SubscriptionData]) bool {
				pending = append(pending, key)
				return true
			})
			if !tt.wantPending {
				require.Empty(t, pending)
				return
			}
			// the subscription accepted by the linked cloud is bound by its first verified event
			require.Len(t, pending, 1)
		})
	}
}
