package service

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/plgd-dev/go-coap/v3/pkg/runner/periodic"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	pbIS "github.com/plgd-dev/hub/v2/identity-store/pb"
	"github.com/plgd-dev/hub/v2/pkg/log"
	kitNetGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	pkgHttpUri "github.com/plgd-dev/hub/v2/pkg/net/http/uri"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	raService "github.com/plgd-dev/hub/v2/resource-aggregate/service"
	"github.com/plgd-dev/kit/v2/codec/json"
	"go.opentelemetry.io/otel/trace"
)

const (
	AuthorizationHeader       string = "Authorization"
	AcceptHeader              string = "Accept"
	AuthorizationBearerPrefix string = "Bearer "
)

type Type string

const (
	Type_Devices  Type = "devices"
	Type_Device   Type = "device"
	Type_Resource Type = "resource"
)

type Subscription struct {
	ID              string
	Type            Type
	LinkedAccountID string
	LinkedCloudID   string
	DeviceID        string
	Href            string
	SigningSecret   string
	CorrelationID   string
}

// String returns a description of the subscription without the signing secret, so it is never written to logs or responses.
func (s Subscription) String() string {
	return fmt.Sprintf("Subscription(ID: %v, Type: %v, LinkedAccountID: %v, LinkedCloudID: %v, DeviceID: %v, Href: %v, CorrelationID: %v)",
		s.ID, s.Type, s.LinkedAccountID, s.LinkedCloudID, s.DeviceID, s.Href, s.CorrelationID)
}

// GoString hides the signing secret also for the %#v verb.
func (s Subscription) GoString() string {
	return s.String()
}

// verifyEventSignature checks the signature of the event in constant time.
func verifyEventSignature(signingSecret string, header events.EventHeader, body []byte) bool {
	calcEventSignature := events.CalculateEventSignature(signingSecret,
		header.ContentType,
		header.EventType,
		header.ID,
		header.SequenceNumber,
		header.EventTimestamp, body)
	return hmac.Equal([]byte(header.EventSignature), []byte(calcEventSignature))
}

type SubscriptionManager struct {
	eventsURL           string
	store               *Store
	raClient            raService.ResourceAggregateClient
	isClient            pbIS.IdentityStoreClient
	cache               *cache.Cache[string, SubscriptionData]
	devicesSubscription *DevicesSubscription
	provider            *oauth2.PlgdProvider
	triggerTask         OnTaskTrigger
	tracerProvider      trace.TracerProvider
	// pendingLock serializes binding of a pending subscription with its withdrawal
	pendingLock sync.Mutex
}

func NewSubscriptionManager(
	eventsURL string,
	isClient pbIS.IdentityStoreClient,
	raClient raService.ResourceAggregateClient,
	store *Store,
	devicesSubscription *DevicesSubscription,
	provider *oauth2.PlgdProvider,
	triggerTask OnTaskTrigger,
	tracerProvider trace.TracerProvider,
) *SubscriptionManager {
	cache := cache.NewCache[string, SubscriptionData]()
	add := periodic.New(devicesSubscription.ctx.Done(), time.Minute*5)
	add(func(now time.Time) bool {
		cache.CheckExpirations(now)
		return true
	})

	return &SubscriptionManager{
		eventsURL:           eventsURL,
		store:               store,
		raClient:            raClient,
		isClient:            isClient,
		devicesSubscription: devicesSubscription,
		cache:               cache,
		provider:            provider,
		triggerTask:         triggerTask,
		tracerProvider:      tracerProvider,
	}
}

func subscribe(ctx context.Context, tracerProvider trace.TracerProvider, href, correlationID string, reqBody events.SubscriptionRequest, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) (resp events.SubscriptionResponse, err error) {
	client := linkedCloud.GetHTTPClient(tracerProvider)
	defer client.CloseIdleConnections()

	r, w := io.Pipe()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, linkedCloud.Endpoint.URL+pkgHttpUri.CanonicalHref(href), r)
	if err != nil {
		return resp, fmt.Errorf("cannot create post request: %w", err)
	}
	req.Header.Set(events.CorrelationIDKey, correlationID)
	req.Header.Set("Accept", events.ContentType_JSON+","+events.ContentType_VNDOCFCBOR)
	req.Header.Set(events.ContentTypeKey, events.ContentType_JSON)
	req.Header.Set(AuthorizationHeader, AuthorizationBearerPrefix+string(linkedAccount.Data.Target().AccessToken))
	req.Header.Set("Connection", "close")
	req.Close = true

	go func() {
		defer func() {
			if errC := w.Close(); errC != nil {
				log.Errorf("failed to close write pipe: %w", errC)
			}
		}()
		errW := json.WriteTo(w, reqBody)
		if errW != nil {
			log.Errorf("cannot encode subscription request to json: %w", errW)
		}
	}()
	httpResp, err := client.Do(req)
	if err != nil {
		return resp, fmt.Errorf("cannot post: %w", err)
	}
	defer func() {
		if errC := httpResp.Body.Close(); errC != nil {
			log.Errorf("failed to close response body stream: %w", errC)
		}
	}()
	if httpResp.StatusCode != http.StatusOK && httpResp.StatusCode != http.StatusCreated {
		return resp, fmt.Errorf("unexpected statusCode %v", httpResp.StatusCode)
	}
	err = json.ReadFrom(io.LimitReader(httpResp.Body, maxLinkedCloudResponseBodySize), &resp)
	if err != nil {
		return resp, fmt.Errorf("%w: %w", errSubscriptionIDUnknown, err)
	}
	if resp.SubscriptionID == "" {
		return resp, errSubscriptionIDUnknown
	}
	return resp, nil
}

// errSubscriptionIDUnknown is returned when the linked cloud accepted the subscription, but its ID cannot be read from
// the response. The subscription cannot be canceled without its ID.
var errSubscriptionIDUnknown = errors.New("the linked cloud accepted the subscription, but its ID cannot be read from the response")

func cancelSubscription(ctx context.Context, tracerProvider trace.TracerProvider, href string, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) error {
	client := linkedCloud.GetHTTPClient(tracerProvider)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, linkedCloud.Endpoint.URL+pkgHttpUri.CanonicalHref(href), nil) //nolint:gosec // G704: the endpoint of a linked cloud configured by its administrator
	if err != nil {
		return fmt.Errorf("cannot create delete request: %w", err)
	}
	req.Header.Set("Token", linkedAccount.ID)
	req.Header.Set("Accept", events.ContentType_JSON+","+events.ContentType_VNDOCFCBOR)
	req.Header.Set(AuthorizationHeader, AuthorizationBearerPrefix+string(linkedAccount.Data.Target().AccessToken))
	req.Header.Set("Connection", "close")
	req.Close = true

	httpResp, err := client.Do(req) //nolint:gosec // G704: the endpoint of a linked cloud configured by its administrator
	if err != nil {
		return fmt.Errorf("cannot delete: %w", err)
	}
	defer func() {
		if errC := httpResp.Body.Close(); errC != nil {
			log.Errorf("failed to close response body stream: %w", errC)
		}
	}()
	if httpResp.StatusCode != http.StatusOK && httpResp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("unexpected statusCode %v", httpResp.StatusCode)
	}
	return nil
}

// lookupSubscriptionData returns the data of the subscription without changing any state. pending is true for a
// subscription that waits for its first event, its ID is bound by bindSubscription after the event is verified.
func (s *SubscriptionManager) lookupSubscriptionData(subscriptionID, correlationID string) (subData SubscriptionData, pending bool, err error) {
	if data := s.cache.Load(correlationID); data != nil {
		return data.Data(), true, nil
	}
	subData, ok := s.store.LoadSubscription(subscriptionID)
	if !ok {
		return SubscriptionData{}, false, fmt.Errorf("cannot load subscription(CorrelationID: %v, ID: %v) from DB: not found",
			correlationID, subscriptionID)
	}
	return subData, false, nil
}

// bindSubscription stores the ID of a pending subscription, received with its first verified event.
// The pending entry is kept until the subscription is stored, so an event received concurrently finds the subscription
// either pending or stored. A subscription withdrawn while its first event was received is not bound.
func (s *SubscriptionManager) bindSubscription(subData SubscriptionData, subscriptionID, correlationID string) (SubscriptionData, error) {
	s.pendingLock.Lock()
	defer s.pendingLock.Unlock()
	if s.cache.Load(correlationID) == nil {
		// bound by an event received concurrently, or withdrawn
		bound, ok := s.store.LoadSubscription(subscriptionID)
		if !ok || bound.subscription.CorrelationID != correlationID {
			return SubscriptionData{}, fmt.Errorf("cannot bind subscription(CorrelationID: %v, ID: %v): not pending anymore", correlationID, subscriptionID)
		}
		return bound, nil
	}
	subData.subscription.ID = subscriptionID
	newSubscription, loaded, err := s.store.LoadOrCreateSubscription(subData.subscription)
	s.cache.Delete(correlationID)
	if err != nil {
		return SubscriptionData{}, fmt.Errorf("cannot store subscription(CorrelationID: %v, ID: %v) to DB: %w", correlationID, subscriptionID, err)
	}
	// a loaded subscription is another subscription: of the same target, or another one with the same ID
	if loaded && newSubscription.subscription.CorrelationID != correlationID {
		return SubscriptionData{}, fmt.Errorf("cannot store subscription(CorrelationID: %v, ID: %v) to DB: duplicit subscription(CorrelationID %v, ID: %v)",
			correlationID, subscriptionID, newSubscription.subscription.CorrelationID, newSubscription.subscription.ID)
	}
	// the stored data contain the current linked account (e.g. refreshed tokens)
	return newSubscription, nil
}

// storeSubscribed stores the subscription after the linked cloud accepted it. A pending subscription that was bound by
// its first event is already stored. A subscription that is not pending anymore and is not stored was withdrawn or
// removed (e.g. canceled by an event), so it is not created again.
func (s *SubscriptionManager) storeSubscribed(sub Subscription) error {
	s.pendingLock.Lock()
	defer s.pendingLock.Unlock()
	if s.cache.Load(sub.CorrelationID) == nil {
		bound, ok := s.store.LoadSubscription(sub.ID)
		if !ok || bound.subscription.CorrelationID != sub.CorrelationID {
			return fmt.Errorf("subscription(CorrelationID: %v, ID: %v) is not pending anymore", sub.CorrelationID, sub.ID)
		}
		return nil
	}
	stored, loaded, err := s.store.LoadOrCreateSubscription(sub)
	s.cache.Delete(sub.CorrelationID)
	if err != nil {
		return err
	}
	if loaded && stored.subscription.CorrelationID != sub.CorrelationID {
		// another subscription of the same target was bound meanwhile, or another subscription has the same ID; the
		// caller cancels this one
		return fmt.Errorf("subscription(CorrelationID: %v, ID: %v) duplicates subscription(CorrelationID: %v, ID: %v)",
			sub.CorrelationID, sub.ID, stored.subscription.CorrelationID, stored.subscription.ID)
	}
	return nil
}

// abortPending ends a pending subscription whose subscribe request failed. A subscription accepted by the linked cloud
// whose ID is unknown stays pending until it expires: its first verified event binds it, so it is not left in the
// linked cloud without the connector knowing it.
func (s *SubscriptionManager) abortPending(correlationID string, err error) {
	if errors.Is(err, errSubscriptionIDUnknown) {
		return
	}
	s.withdrawPending(correlationID)
}

// withdrawPending removes a pending subscription, an event received later does not bind it.
func (s *SubscriptionManager) withdrawPending(correlationID string) {
	s.pendingLock.Lock()
	defer s.pendingLock.Unlock()
	s.cache.Delete(correlationID)
}

// confirmSubscription checks that a bound subscription was not canceled while its event was received. An event that
// is confirmed is processed also if the subscription is canceled meanwhile (e.g. while the tokens are refreshed): the
// cancellation is not serialized with the processing of events that were already accepted.
func (s *SubscriptionManager) confirmSubscription(subData SubscriptionData) error {
	current, ok := s.store.LoadSubscription(subData.subscription.ID)
	if !ok || current.subscription.CorrelationID != subData.subscription.CorrelationID {
		return fmt.Errorf("cannot load subscription(CorrelationID: %v, ID: %v): canceled", subData.subscription.CorrelationID, subData.subscription.ID)
	}
	return nil
}

func (s *SubscriptionManager) handleEvent(ctx context.Context, header events.EventHeader, subData SubscriptionData, body []byte) (int, error) {
	if !verifyEventSignature(subData.subscription.SigningSecret, header, body) {
		log.Debugf("invalid event signature for subscription %v", header.ID)
		return http.StatusBadRequest, errors.New("invalid event signature")
	}

	var err error
	subData.linkedAccount, err = refreshTokens(ctx, s.tracerProvider, subData.linkedAccount, subData.linkedCloud, s.provider, s.store)
	if err != nil {
		return http.StatusInternalServerError, fmt.Errorf("cannot refresh token: %w", err)
	}

	ctx = kitNetGrpc.CtxWithToken(ctx, subData.linkedAccount.Data.Origin().AccessToken.String())
	if header.EventType == events.EventType_SubscriptionCanceled {
		err = s.handleCancelEvent(header)
		if err != nil {
			return http.StatusGone, fmt.Errorf("cannot cancel subscription: %w", err)
		}
		return http.StatusOK, nil
	}

	switch subData.subscription.Type {
	case Type_Devices:
		err = s.handleDevicesEvent(ctx, header, body, subData)
	case Type_Device:
		err = s.handleDeviceEvent(ctx, header, body, subData)
	case Type_Resource:
		err = s.handleResourceEvent(ctx, header, body, subData)
	default:
		return http.StatusBadRequest, fmt.Errorf("cannot handle event %v: handler not found", header.EventType)
	}
	if err != nil {
		return http.StatusBadRequest, err
	}
	return http.StatusOK, nil
}

type LinkedAccountHandler struct {
	linkedAccounts map[string]store.LinkedAccount
}

func (h *LinkedAccountHandler) Handle(ctx context.Context, iter store.LinkedAccountIter) (err error) {
	for {
		var s store.LinkedAccount
		if !iter.Next(ctx, &s) {
			break
		}
		if h.linkedAccounts == nil {
			h.linkedAccounts = make(map[string]store.LinkedAccount)
		}
		h.linkedAccounts[s.ID] = s
	}
	return iter.Err()
}

func (s *SubscriptionManager) handleCancelEvent(header events.EventHeader) error {
	_, ok := s.store.PullOutSubscription(header.ID)
	if !ok {
		return fmt.Errorf("cannot cancel subscription %v: not found", header.ID)
	}
	return nil
}

type SubscriptionData struct {
	linkedAccount store.LinkedAccount
	linkedCloud   store.LinkedCloud
	subscription  Subscription
}

func (s *SubscriptionManager) Run(ctx context.Context, interval time.Duration) {
	for {
		for _, task := range s.store.DumpTasks() {
			s.triggerTask(task)
		}
		for _, data := range s.store.DumpDevices() {
			err := s.devicesSubscription.Add(ctx, data.subscription.DeviceID, data.linkedAccount, data.linkedCloud)
			if err != nil {
				log.Errorf("cannot add device %v from subscriptions to devicesSubscription: %w", data.subscription.DeviceID, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
