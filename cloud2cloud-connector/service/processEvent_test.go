package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/stretchr/testify/require"
)

// failingReader fails the test when the body is read.
type failingReader struct {
	t *testing.T
}

func (r failingReader) Read([]byte) (int, error) {
	r.t.Error("body must not be read")
	return 0, io.EOF
}

func newTestEventRequest(subscriptionID, signature string, body io.Reader) *http.Request {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/events", body)
	r.Header.Set(events.SubscriptionIDKey, subscriptionID)
	r.Header.Set(events.EventTypeKey, string(events.EventType_DevicesRegistered))
	r.Header.Set(events.ContentTypeKey, events.ContentType_JSON)
	r.Header.Set(events.SequenceNumberKey, "1")
	r.Header.Set(events.EventTimestampKey, strconv.FormatInt(time.Now().Unix(), 10))
	r.Header.Set(events.EventSignatureKey, signature)
	return r
}

func TestProcessEvent(t *testing.T) {
	tests := []struct {
		name           string
		subscriptionID string
		body           func(t *testing.T) io.Reader
		maxBodySize    int64
		wantCode       int
	}{
		{
			name:           "invalid signature",
			subscriptionID: "sub",
			body:           func(*testing.T) io.Reader { return bytes.NewBufferString("[]") },
			wantCode:       http.StatusBadRequest,
		},
		{
			name:           "unknown subscription does not read body",
			subscriptionID: "unknown",
			body:           func(t *testing.T) io.Reader { return failingReader{t: t} },
			wantCode:       http.StatusGone,
		},
		{
			name:           "body too large",
			subscriptionID: "sub",
			body:           func(*testing.T) io.Reader { return bytes.NewReader(make([]byte, 1024)) },
			maxBodySize:    16,
			wantCode:       http.StatusRequestEntityTooLarge,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rh := newTestRequestHandler(t)
			if tt.maxBodySize > 0 {
				rh.maxRequestBodySize = tt.maxBodySize
			}
			w := httptest.NewRecorder()
			rh.ProcessEvent(w, newTestEventRequest(tt.subscriptionID, "bad", tt.body(t)))
			require.Equal(t, tt.wantCode, w.Code)
			requireNoSecrets(t, w.Body.String())
		})
	}
}

func TestVerifyEventSignature(t *testing.T) {
	header := events.EventHeader{
		ID:             "sub",
		ContentType:    events.ContentType_JSON,
		EventType:      events.EventType_DevicesRegistered,
		SequenceNumber: 1,
		EventTimestamp: time.Unix(1000, 0),
	}
	body := []byte("[]")
	header.EventSignature = events.CalculateEventSignature(testSigningSecret, header.ContentType, header.EventType, header.ID, header.SequenceNumber, header.EventTimestamp, body)
	require.True(t, verifyEventSignature(testSigningSecret, header, body))
	require.False(t, verifyEventSignature("other", header, body))
	require.False(t, verifyEventSignature(testSigningSecret, header, []byte("[{}]")))
	header.EventSignature = ""
	require.False(t, verifyEventSignature(testSigningSecret, header, body))
}

func TestProcessEventDoesNotBindPendingSubscriptionWithInvalidSignature(t *testing.T) {
	rh := newTestRequestHandler(t)
	pending := SubscriptionData{subscription: Subscription{
		Type:            Type_Devices,
		LinkedAccountID: "victimAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}}
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(pending, time.Now().Add(time.Minute), nil))

	r := newTestEventRequest("forged", "bad", bytes.NewBufferString("[]"))
	r.Header.Set(events.CorrelationIDKey, "pending")
	w := httptest.NewRecorder()
	rh.ProcessEvent(w, r)
	require.Equal(t, http.StatusBadRequest, w.Code)

	// the pending subscription is neither bound nor removed from the cache
	require.NotNil(t, rh.subManager.cache.Load("pending"))
	_, ok := rh.store.LoadSubscription("forged")
	require.False(t, ok)
}

func TestBindSubscriptionNotPendingAnymore(t *testing.T) {
	rh := newTestRequestHandler(t)
	pending := SubscriptionData{subscription: Subscription{
		Type:            Type_Devices,
		LinkedAccountID: "victimAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}}
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(pending, time.Now().Add(time.Minute), nil))
	subData, isPending, err := rh.subManager.lookupSubscriptionData("new", "pending")
	require.NoError(t, err)
	require.True(t, isPending)

	// the subscription is withdrawn while its first event is received
	rh.subManager.withdrawPending("pending")
	_, err = rh.subManager.bindSubscription(subData, "new", "pending")
	require.Error(t, err)
	_, ok := rh.store.LoadSubscription("new")
	require.False(t, ok)
}

func TestBindSubscription(t *testing.T) {
	rh := newTestRequestHandler(t)
	// the linked account has one devices subscription
	_, ok := rh.store.PullOutSubscription("sub")
	require.True(t, ok)
	pending := SubscriptionData{subscription: Subscription{
		Type:            Type_Devices,
		LinkedAccountID: "victimAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}}
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(pending, time.Now().Add(time.Minute), nil))
	subData, _, err := rh.subManager.lookupSubscriptionData("new", "pending")
	require.NoError(t, err)
	_, err = rh.subManager.bindSubscription(subData, "new", "pending")
	require.NoError(t, err)
	require.Nil(t, rh.subManager.cache.Load("pending"))
	_, ok = rh.store.LoadSubscription("new")
	require.True(t, ok)
	// an event received concurrently with the first event is accepted
	_, err = rh.subManager.bindSubscription(subData, "new", "pending")
	require.NoError(t, err)
	// another subscription ID is not bound to the claimed pending entry
	_, err = rh.subManager.bindSubscription(subData, "other", "pending")
	require.Error(t, err)
}

func TestConfirmSubscriptionCanceled(t *testing.T) {
	rh := newTestRequestHandler(t)
	subData, isPending, err := rh.subManager.lookupSubscriptionData("sub", "corr")
	require.NoError(t, err)
	require.False(t, isPending)
	require.NoError(t, rh.subManager.confirmSubscription(subData))

	// the subscription is canceled while its event is received
	_, ok := rh.store.PullOutSubscription("sub")
	require.True(t, ok)
	require.Error(t, rh.subManager.confirmSubscription(subData))
}

func TestBindSubscriptionConcurrentEvents(t *testing.T) {
	rh := newTestRequestHandler(t)
	_, ok := rh.store.PullOutSubscription("sub")
	require.True(t, ok)
	pending := SubscriptionData{subscription: Subscription{
		Type:            Type_Devices,
		LinkedAccountID: "victimAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}}
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(pending, time.Now().Add(time.Minute), nil))

	// all events received concurrently with the first event are accepted
	// all events find the pending subscription before any of them binds it, so all but one bind finds the pending
	// entry removed by another event
	const n = 16
	var wg sync.WaitGroup
	var looked sync.WaitGroup
	looked.Add(n)
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			subData, isPending, err := rh.subManager.lookupSubscriptionData("new", "pending")
			looked.Done()
			looked.Wait()
			if err == nil && !isPending {
				err = errors.New("the subscription is not pending")
			}
			if err == nil {
				_, err = rh.subManager.bindSubscription(subData, "new", "pending")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	_, ok = rh.store.LoadSubscription("new")
	require.True(t, ok)
	require.Nil(t, rh.subManager.cache.Load("pending"))
}

func TestStoreSubscribed(t *testing.T) {
	rh := newTestRequestHandler(t)
	// the linked account has one devices subscription
	_, ok := rh.store.PullOutSubscription("sub")
	require.True(t, ok)
	sub := Subscription{
		ID:              "new",
		Type:            Type_Devices,
		LinkedAccountID: "victimAccount",
		LinkedCloudID:   "cloud",
		SigningSecret:   testSigningSecret,
		CorrelationID:   "pending",
	}
	// the subscription is stored and is not pending anymore, so an event received later does not create it again
	rh.subManager.cache.LoadOrStore("pending", cache.NewElement(SubscriptionData{subscription: sub}, time.Now().Add(time.Minute), nil))
	require.NoError(t, rh.subManager.storeSubscribed(sub))
	require.Nil(t, rh.subManager.cache.Load("pending"))
	_, ok = rh.store.LoadSubscription("new")
	require.True(t, ok)

	// the subscription is removed (e.g. canceled): an event for it is not accepted
	_, ok = rh.store.PullOutSubscription("new")
	require.True(t, ok)
	_, isPending, err := rh.subManager.lookupSubscriptionData("new", "pending")
	require.Error(t, err)
	require.False(t, isPending)

	// a pending subscription bound by its first event is already stored
	sub.CorrelationID = "pending2"
	rh.subManager.cache.LoadOrStore("pending2", cache.NewElement(SubscriptionData{subscription: sub}, time.Now().Add(time.Minute), nil))
	subData, _, err := rh.subManager.lookupSubscriptionData("new", "pending2")
	require.NoError(t, err)
	_, err = rh.subManager.bindSubscription(subData, "new", "pending2")
	require.NoError(t, err)
	require.NoError(t, rh.subManager.storeSubscribed(sub))

	// a subscription bound and then canceled before the subscribe stores it is not created again
	_, ok = rh.store.PullOutSubscription("new")
	require.True(t, ok)
	require.Error(t, rh.subManager.storeSubscribed(sub))
	_, ok = rh.store.LoadSubscription("new")
	require.False(t, ok)
}

func TestCheckEventTimestamp(t *testing.T) {
	now := time.Now()
	require.NoError(t, checkEventTimestamp(now, now, time.Minute))
	require.NoError(t, checkEventTimestamp(now.Add(-time.Minute), now, time.Minute))
	require.NoError(t, checkEventTimestamp(now.Add(time.Minute), now, time.Minute))
	// an event recorded earlier is not accepted again
	require.Error(t, checkEventTimestamp(now.Add(-time.Minute-time.Second), now, time.Minute))
	// the clock of the linked cloud is too far ahead
	require.Error(t, checkEventTimestamp(now.Add(time.Minute+time.Second), now, time.Minute))
}

func TestProcessEventOldTimestamp(t *testing.T) {
	rh := newTestRequestHandler(t)
	r := newTestEventRequest("sub", "signature", failingReader{t: t})
	r.Header.Set(events.EventTimestampKey, strconv.FormatInt(time.Now().Add(-DefaultMaxEventAge-time.Minute).Unix(), 10))
	w := httptest.NewRecorder()
	rh.ProcessEvent(w, r)
	// the body of an old event is not read
	require.Equal(t, http.StatusBadRequest, w.Code)
}
