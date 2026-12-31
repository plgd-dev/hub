package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
			name:        "accepted without an ID",
			status:      http.StatusCreated,
			body:        "{}",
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

func TestStoreSubscribedDuplicate(t *testing.T) {
	rh := newTestRequestHandler(t)
	// the linked account has the devices subscription "sub", e.g. bound by an event of an earlier attempt
	sub := Subscription{
		ID:              "other",
		Type:            Type_Devices,
		LinkedAccountID: "victimAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(SubscriptionData{subscription: sub}, time.Now().Add(time.Minute), nil))
	// the caller cancels the duplicate subscription
	require.Error(t, rh.subManager.storeSubscribed(sub))
	require.Nil(t, rh.subManager.cache.Load("pending"))
	_, ok := rh.store.LoadSubscription("other")
	require.False(t, ok)
	_, ok = rh.store.LoadSubscription("sub")
	require.True(t, ok)
}

func TestStoreSubscribedCollidingID(t *testing.T) {
	rh := newTestRequestHandler(t)
	// the linked cloud returns the ID of the stored subscription "sub" of another linked account
	sub := Subscription{
		ID:              "sub",
		Type:            Type_Devices,
		LinkedAccountID: "attackerAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(SubscriptionData{subscription: sub}, time.Now().Add(time.Minute), nil))
	// the caller cancels the subscription
	require.Error(t, rh.subManager.storeSubscribed(sub))
	require.Nil(t, rh.subManager.cache.Load("pending"))
	stored, ok := rh.store.LoadSubscription("sub")
	require.True(t, ok)
	require.Equal(t, "corr", stored.subscription.CorrelationID)
}

func TestBindSubscriptionCollidingID(t *testing.T) {
	rh := newTestRequestHandler(t)
	// the first event of a pending subscription carries the ID of the stored subscription "sub" of another linked
	// account
	sub := Subscription{
		Type:            Type_Devices,
		LinkedAccountID: "attackerAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}
	subData := SubscriptionData{subscription: sub}
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(subData, time.Now().Add(time.Minute), nil))
	_, err := rh.subManager.bindSubscription(subData, "sub", "pending")
	require.Error(t, err)
	require.Nil(t, rh.subManager.cache.Load("pending"))
	stored, ok := rh.store.LoadSubscription("sub")
	require.True(t, ok)
	require.Equal(t, "corr", stored.subscription.CorrelationID)
}
