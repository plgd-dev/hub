package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/plgd-dev/hub/v2/pkg/log"
	"github.com/stretchr/testify/require"
)

type memStore struct {
	mutex sync.Mutex
	subs  map[string]store.Subscription
}

func (s *memStore) SaveSubscription(_ context.Context, sub store.Subscription) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.subs[sub.ID] = sub
	return nil
}

func (s *memStore) PopSubscription(_ context.Context, subscriptionID string) (store.Subscription, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	sub, ok := s.subs[subscriptionID]
	if !ok {
		return store.Subscription{}, errors.New("not found")
	}
	delete(s.subs, subscriptionID)
	return sub, nil
}

type memIter struct {
	subs []store.Subscription
}

func (i *memIter) Next(_ context.Context, s *store.Subscription) bool {
	if len(i.subs) == 0 {
		return false
	}
	*s = i.subs[0]
	i.subs = i.subs[1:]
	return true
}

func (i *memIter) Err() error {
	return nil
}

func (s *memStore) LoadSubscriptions(ctx context.Context, _ store.SubscriptionQuery, h store.SubscriptionHandler) error {
	s.mutex.Lock()
	subs := make([]store.Subscription, 0, len(s.subs))
	for _, sub := range s.subs {
		subs = append(subs, sub)
	}
	s.mutex.Unlock()
	return h.Handle(ctx, &memIter{subs: subs})
}

func (s *memStore) IncrementSubscriptionSequenceNumber(context.Context, string) (uint64, error) {
	return 0, nil
}

func (s *memStore) SetInitialized(context.Context, string) error {
	return nil
}

func (s *memStore) has(id string) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	_, ok := s.subs[id]
	return ok
}

const testTokenSecret = "secret"

func makeTestTokenWithSecret(t *testing.T, claims jwt.MapClaims, secret string) string {
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	require.NoError(t, err)
	return token
}

func makeTestToken(t *testing.T, claims jwt.MapClaims) string {
	return makeTestTokenWithSecret(t, claims, testTokenSecret)
}

// hmacValidator verifies the signature of the test tokens.
type hmacValidator struct{}

func (hmacValidator) ParseWithClaims(_ context.Context, token string, claims jwt.Claims) error {
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (interface{}, error) {
		return []byte(testTokenSecret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	return err
}

func TestLoadSubscriptionsSetsOwnerOfLegacySubscriptions(t *testing.T) {
	const ownerClaim = "https://plgd.dev/owner"
	st := &memStore{subs: map[string]store.Subscription{
		"legacy":   {ID: "legacy", AccessToken: makeTestToken(t, jwt.MapClaims{ownerClaim: "owner"})},
		"recorded": {ID: "recorded", AccessToken: makeTestToken(t, jwt.MapClaims{ownerClaim: "other"}), Owner: "owner2"},
		"noClaim":  {ID: "noClaim", AccessToken: makeTestToken(t, jwt.MapClaims{"sub": "1"})},
	}}
	subMgr := NewSubscriptionManager(context.Background(), st, nil, time.Second, nil, ownerClaim)
	require.NoError(t, subMgr.LoadSubscriptions())
	for id, want := range map[string]string{"legacy": "owner", "recorded": "owner2", "noClaim": ""} {
		sub, ok := subMgr.Load(id)
		require.True(t, ok)
		require.Equal(t, want, sub.Owner, id)
	}
}

func TestSubscriptionOwnerCheck(t *testing.T) {
	const (
		ownerClaim = "https://plgd.dev/owner"
		deviceID   = "00000000-0000-0000-0000-000000000001"
		device2ID  = "00000000-0000-0000-0000-000000000002"
		href       = "/light/1"
		devicesID  = "10000000-0000-0000-0000-000000000001"
		deviceSID  = "10000000-0000-0000-0000-000000000002"
		resourceID = "10000000-0000-0000-0000-000000000003"
		noOwnerID  = "10000000-0000-0000-0000-000000000004"
	)
	ownerToken := makeTestToken(t, jwt.MapClaims{ownerClaim: "owner", "sub": "1"})
	otherToken := makeTestToken(t, jwt.MapClaims{ownerClaim: "other", "sub": "1"})
	missingClaimToken := makeTestToken(t, jwt.MapClaims{"sub": "1"})
	forgedToken := makeTestTokenWithSecret(t, jwt.MapClaims{ownerClaim: "owner", "sub": "1"}, "other secret")

	var canceledMutex sync.Mutex
	canceled := make(map[string]bool)
	emit := func(_ context.Context, eventType events.EventType, s store.Subscription, _ incrementSubscriptionSequenceNumberFunc, _ interface{}) (bool, error) {
		if eventType == events.EventType_SubscriptionCanceled {
			canceledMutex.Lock()
			canceled[s.ID] = true
			canceledMutex.Unlock()
		}
		return false, nil
	}

	isCanceled := func(id string) bool {
		canceledMutex.Lock()
		defer canceledMutex.Unlock()
		return canceled[id]
	}

	st := &memStore{subs: make(map[string]store.Subscription)}
	subMgr := NewSubscriptionManager(context.Background(), st, nil, time.Second, emit, ownerClaim)
	for _, sub := range []store.Subscription{
		{ID: devicesID, Type: store.Type_Devices, AccessToken: ownerToken, Owner: "owner"},
		{ID: deviceSID, Type: store.Type_Device, DeviceID: deviceID, AccessToken: ownerToken, Owner: "owner"},
		{ID: resourceID, Type: store.Type_Resource, DeviceID: deviceID, Href: href, AccessToken: ownerToken, Owner: "owner"},
		{ID: noOwnerID, Type: store.Type_Devices, AccessToken: missingClaimToken},
	} {
		sub.URL = "https://example.com/events"
		sub.EventTypes = events.EventTypes{events.EventType_ResourceChanged}
		require.NoError(t, subMgr.Store(context.Background(), sub))
	}

	rh := NewRequestHandler(nil, nil, subMgr, emit, &destinationPolicy{}, hmacValidator{}, ownerClaim)
	allowAll := func(ctx context.Context, _, _ string) (context.Context, error) { return ctx, nil }
	router := NewHTTP(rh, allowAll, log.Get())

	devicesPath := "/api/v1/devices/subscriptions/"
	devicePath := func(devID string) string { return "/api/v1/devices/" + devID + "/subscriptions/" }
	resourcePath := func(devID, h string) string { return "/api/v1/devices/" + devID + h + "/subscriptions/" }

	tests := []struct {
		name       string
		method     string
		path       string
		token      string
		wantCode   int
		wantExists string // subscription that must still exist after the request
		wantGone   string // subscription that must be removed by the request
	}{
		{name: "other owner retrieves devices subscription", method: http.MethodGet, path: devicesPath + devicesID, token: otherToken, wantCode: http.StatusNotFound},
		{name: "other owner retrieves device subscription", method: http.MethodGet, path: devicePath(deviceID) + deviceSID, token: otherToken, wantCode: http.StatusNotFound},
		{name: "other owner retrieves resource subscription", method: http.MethodGet, path: resourcePath(deviceID, href) + resourceID, token: otherToken, wantCode: http.StatusNotFound},
		{name: "other owner cancels devices subscription", method: http.MethodDelete, path: devicesPath + devicesID, token: otherToken, wantCode: http.StatusNotFound, wantExists: devicesID},
		{name: "other owner cancels device subscription", method: http.MethodDelete, path: devicePath(deviceID) + deviceSID, token: otherToken, wantCode: http.StatusNotFound, wantExists: deviceSID},
		{name: "other owner cancels resource subscription", method: http.MethodDelete, path: resourcePath(deviceID, href) + resourceID, token: otherToken, wantCode: http.StatusNotFound, wantExists: resourceID},
		{name: "token without owner claim", method: http.MethodDelete, path: devicesPath + devicesID, token: missingClaimToken, wantCode: http.StatusUnauthorized, wantExists: devicesID},
		{name: "token with invalid signature", method: http.MethodDelete, path: devicesPath + devicesID, token: forgedToken, wantCode: http.StatusUnauthorized, wantExists: devicesID},
		{name: "subscription without owner", method: http.MethodDelete, path: devicesPath + noOwnerID, token: ownerToken, wantCode: http.StatusNotFound, wantExists: noOwnerID},
		{name: "unknown subscription", method: http.MethodGet, path: devicesPath + "10000000-0000-0000-0000-0000000000ff", token: ownerToken, wantCode: http.StatusNotFound},
		{name: "devices subscription via device path", method: http.MethodDelete, path: devicePath(deviceID) + devicesID, token: ownerToken, wantCode: http.StatusNotFound, wantExists: devicesID},
		{name: "device subscription via devices path", method: http.MethodGet, path: devicesPath + deviceSID, token: ownerToken, wantCode: http.StatusNotFound},
		{name: "device subscription of other device", method: http.MethodDelete, path: devicePath(device2ID) + deviceSID, token: ownerToken, wantCode: http.StatusBadRequest, wantExists: deviceSID},
		{name: "resource subscription of other device", method: http.MethodGet, path: resourcePath(device2ID, href) + resourceID, token: ownerToken, wantCode: http.StatusBadRequest},
		{name: "resource subscription of other href", method: http.MethodDelete, path: resourcePath(deviceID, "/light/2") + resourceID, token: ownerToken, wantCode: http.StatusBadRequest, wantExists: resourceID},
		{name: "owner retrieves devices subscription", method: http.MethodGet, path: devicesPath + devicesID, token: ownerToken, wantCode: http.StatusOK},
		{name: "owner retrieves device subscription", method: http.MethodGet, path: devicePath(deviceID) + deviceSID, token: ownerToken, wantCode: http.StatusOK},
		{name: "owner retrieves resource subscription", method: http.MethodGet, path: resourcePath(deviceID, href) + resourceID, token: ownerToken, wantCode: http.StatusOK},
		{name: "owner cancels devices subscription", method: http.MethodDelete, path: devicesPath + devicesID, token: ownerToken, wantCode: http.StatusAccepted, wantGone: devicesID},
		{name: "owner cancels device subscription", method: http.MethodDelete, path: devicePath(deviceID) + deviceSID, token: ownerToken, wantCode: http.StatusAccepted, wantGone: deviceSID},
		{name: "owner cancels resource subscription", method: http.MethodDelete, path: resourcePath(deviceID, href) + resourceID, token: ownerToken, wantCode: http.StatusAccepted, wantGone: resourceID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), tt.method, tt.path, nil)
			req.Header.Set("Authorization", "bearer "+tt.token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
			if tt.wantExists != "" {
				require.True(t, st.has(tt.wantExists))
				_, ok := subMgr.Load(tt.wantExists)
				require.True(t, ok)
				require.False(t, isCanceled(tt.wantExists))
			}
			if tt.wantGone != "" {
				require.False(t, st.has(tt.wantGone))
				_, ok := subMgr.Load(tt.wantGone)
				require.False(t, ok)
				require.True(t, isCanceled(tt.wantGone))
			}
		})
	}
}

func TestUnsubscribeWhenCancelEventFails(t *testing.T) {
	const (
		ownerClaim = "https://plgd.dev/owner"
		subID      = "10000000-0000-0000-0000-000000000001"
	)
	ownerToken := makeTestToken(t, jwt.MapClaims{ownerClaim: "owner", "sub": "1"})
	emit := func(context.Context, events.EventType, store.Subscription, incrementSubscriptionSequenceNumberFunc, interface{}) (bool, error) {
		return false, errors.New("events URL is not allowed")
	}
	st := &memStore{subs: make(map[string]store.Subscription)}
	subMgr := NewSubscriptionManager(context.Background(), st, nil, time.Second, emit, ownerClaim)
	require.NoError(t, subMgr.Store(context.Background(), store.Subscription{
		ID: subID, Type: store.Type_Devices, AccessToken: ownerToken, Owner: "owner",
		URL: "http://127.0.0.1/events", EventTypes: events.EventTypes{events.EventType_DevicesOnline},
	}))
	rh := NewRequestHandler(nil, nil, subMgr, emit, &destinationPolicy{}, hmacValidator{}, ownerClaim)
	allowAll := func(ctx context.Context, _, _ string) (context.Context, error) { return ctx, nil }
	router := NewHTTP(rh, allowAll, log.Get())

	req := httptest.NewRequestWithContext(context.Background(), http.MethodDelete, "/api/v1/devices/subscriptions/"+subID, nil)
	req.Header.Set("Authorization", "bearer "+ownerToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.False(t, st.has(subID))
	_, ok := subMgr.Load(subID)
	require.False(t, ok)
}
