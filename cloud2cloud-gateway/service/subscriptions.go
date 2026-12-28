package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/plgd-dev/hub/v2/grpc-gateway/client"
	"github.com/plgd-dev/hub/v2/grpc-gateway/pb"
	"github.com/plgd-dev/hub/v2/pkg/log"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Subscription interface {
	Cancel() (func(), error)
}

var errSubscriptionRemoved = errors.New("subscription was removed")

type SubscriptionData struct {
	incrementSubscriptionSequenceNumber func(ctx context.Context, subscriptionID string) (uint64, error)
	setInitialized                      func(ctx context.Context, subscriptionID string) error
	gwClient                            pb.GrpcGatewayClient

	mutex   sync.Mutex
	sub     Subscription
	data    store.Subscription
	removed bool
}

func (s *SubscriptionData) Subscription() Subscription {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.sub
}

func (s *SubscriptionData) Data() store.Subscription {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.data
}

func (s *SubscriptionData) Store(sub Subscription) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.sub = sub
}

// markRemoved marks the subscription as removed and returns its connection. A connection which is created after the
// removal is not attached.
func (s *SubscriptionData) markRemoved() Subscription {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.removed = true
	return s.sub
}

// detachRemoved marks the subscription as removed and detaches its connection (used by a handler of the connection: the
// removal must not wait for the connection which invokes the handler). The connection of the handler h (can be nil) is
// marked closed, so it is not attached if the removal is reverted before the connection is attached.
func (s *SubscriptionData) detachRemoved(h *closeEventHandler) Subscription {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.removed = true
	if h != nil {
		h.closed = true
	}
	sub := s.sub
	s.sub = nil
	return sub
}

// restore reverts markRemoved (the removal failed) if store makes the subscription available again. Both run under the
// lock, so a handler of the connection which removes the subscription meanwhile waits until the subscription is
// available and then removes it. If store fails (another subscription with the ID was stored), the subscription stays
// removed and its detached connection is returned.
func (s *SubscriptionData) restore(store func() bool) Subscription {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if !store() {
		sub := s.sub
		s.sub = nil
		return sub
	}
	s.removed = false
	return nil
}

// releaseConnection marks the connection of the handler closed and drops it, if it is attached, without marking the
// subscription removed (Run connects the subscription again). The connection of another handler is not dropped, and
// a connection closed before it is attached is not attached.
func (s *SubscriptionData) releaseConnection(h *closeEventHandler) Subscription {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	h.closed = true
	if h.conn == nil || s.sub != h.conn {
		return nil
	}
	s.sub = nil
	return h.conn
}

// cancelConnectionNoWait closes the connection from a handler of the connection (waiting for it would never end).
func cancelConnectionNoWait(sub Subscription, subscriptionID string) {
	if sub == nil {
		return
	}
	if _, err := sub.Cancel(); err != nil {
		log.Debugf("cannot cancel the connection of subscription %v: %v", subscriptionID, err)
	}
}

func (s *SubscriptionData) isRejected(h *closeEventHandler) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return h.rejected
}

func (s *SubscriptionData) isRemoved() bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.removed
}

var (
	errAlreadyConnected = errors.New("is already connected")
	errConnectionClosed = errors.New("connection was closed")
)

// attach stores the connection of the handler (h can be nil) unless the subscription was removed, it has a connection
// or the connection was closed before it is attached.
func (s *SubscriptionData) attach(sub Subscription, h *closeEventHandler) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.removed {
		return errSubscriptionRemoved
	}
	if s.sub != nil {
		if h != nil {
			// the errors of the rejected connection do not remove the subscription
			h.rejected = true
		}
		return errAlreadyConnected
	}
	if h != nil {
		if h.closed {
			return errConnectionClosed
		}
		h.conn = sub
	}
	s.sub = sub
	return nil
}

func cancelConnection(sub Subscription) {
	wait, err := sub.Cancel()
	if err == nil {
		wait()
	}
}

func (s *SubscriptionData) detectDevicesState(ctx context.Context) (hasDevice, hasOnline, hasOffline bool, err error) {
	client, err := s.gwClient.GetDevicesMetadata(ctx, &pb.GetDevicesMetadataRequest{})
	if err != nil {
		return false, false, false, err
	}
	for {
		d, err := client.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if status.Convert(err).Code() == codes.NotFound {
			break
		}
		if err != nil {
			return false, false, false, err
		}
		hasDevice = true
		if d.GetConnection().IsOnline() {
			hasOnline = true
		} else {
			hasOffline = true
		}
	}
	return hasDevice, hasOnline, hasOffline, nil
}

func (s *SubscriptionData) getEventsToEmitForDevicesSubscription(ctx context.Context) ([]events.EventType, error) {
	hasDev, hasOnlineDev, hasOfflineDev, err := s.detectDevicesState(ctx)
	if err != nil {
		return nil, err
	}
	var eventTypes []events.EventType
	if s.data.EventTypes.Has(events.EventType_DevicesRegistered) && !hasDev {
		eventTypes = append(eventTypes, events.EventType_DevicesRegistered)
	}
	if s.data.EventTypes.Has(events.EventType_DevicesUnregistered) {
		eventTypes = append(eventTypes, events.EventType_DevicesUnregistered)
	}
	if s.data.EventTypes.Has(events.EventType_DevicesOnline) && !hasOnlineDev {
		eventTypes = append(eventTypes, events.EventType_DevicesOnline)
	}
	if s.data.EventTypes.Has(events.EventType_DevicesOffline) && !hasOfflineDev {
		eventTypes = append(eventTypes, events.EventType_DevicesOffline)
	}
	return eventTypes, nil
}

func (s *SubscriptionData) getDevicesOnlineOfflineEventHandler(emitEvent emitEventFunc) interface{} {
	devsHandler := devicesSubscriptionHandler{
		subData:   s,
		emitEvent: emitEvent,
	}
	switch {
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered) && s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		return &devsHandler
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered):
		return &devicesRegisteredOnlineOfflineHandler{
			h: &devsHandler,
		}
	case s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		return &devicesUnregisteredOnlineOfflineHandler{
			h: &devsHandler,
		}
	}

	return &devicesOnlineOfflineHandler{
		h: &devsHandler,
	}
}

func (s *SubscriptionData) getDevicesOnlineEventHandler(emitEvent emitEventFunc) interface{} {
	devsHandler := devicesSubscriptionHandler{
		subData:   s,
		emitEvent: emitEvent,
	}

	switch {
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered) && s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		return &devicesRegisteredUnregisteredOnlineHandler{
			h: &devsHandler,
		}
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered):
		return &devicesRegisteredOnlineHandler{
			h: &devsHandler,
		}
	case s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		return &devicesUnregisteredOnlineHandler{
			h: &devsHandler,
		}
	}

	return &devicesOnlineHandler{
		h: &devsHandler,
	}
}

func (s *SubscriptionData) getDevicesOfflineEventHandler(emitEvent emitEventFunc) interface{} {
	devsHandler := devicesSubscriptionHandler{
		subData:   s,
		emitEvent: emitEvent,
	}

	switch {
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered) && s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		return &devicesRegisteredUnregisteredOfflineHandler{
			h: &devsHandler,
		}
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered):
		return &devicesRegisteredOfflineHandler{
			h: &devsHandler,
		}
	case s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		return &devicesUnregisteredOfflineHandler{
			h: &devsHandler,
		}
	}

	return &devicesOfflineHandler{
		h: &devsHandler,
	}
}

func (s *SubscriptionData) getEventHandlerForDevicesSubscription(emitEvent emitEventFunc) (interface{}, error) {
	devsHandler := devicesSubscriptionHandler{
		subData:   s,
		emitEvent: emitEvent,
	}

	isOnlineEvent := s.data.EventTypes.Has(events.EventType_DevicesOnline)
	isOfflineEvent := s.data.EventTypes.Has(events.EventType_DevicesOffline)
	switch {
	case isOnlineEvent && isOfflineEvent:
		return s.getDevicesOnlineOfflineEventHandler(emitEvent), nil
	case isOnlineEvent:
		return s.getDevicesOnlineEventHandler(emitEvent), nil
	case isOfflineEvent:
		return s.getDevicesOfflineEventHandler(emitEvent), nil
	}

	var eventHandler interface{}
	switch {
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered) && s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		eventHandler = &devicesRegisteredUnregisteredHandler{
			h: &devsHandler,
		}
	case s.data.EventTypes.Has(events.EventType_DevicesRegistered):
		eventHandler = &devicesRegisteredHandler{
			h: &devsHandler,
		}
	case s.data.EventTypes.Has(events.EventType_DevicesUnregistered):
		eventHandler = &devicesUnregisteredHandler{
			h: &devsHandler,
		}
	default:
		return nil, fmt.Errorf("unsupported subscription event types %+v", s.data.EventTypes)
	}
	return eventHandler, nil
}

func (s *SubscriptionData) createDevicesSubscription(ctx context.Context, emitEvent emitEventFunc, closeEventHandler *closeEventHandler) (Subscription, error) {
	createSubDevicesError := func(err error) error {
		return fmt.Errorf("createDevicesSubscription: %w", err)
	}

	if !s.data.Initialized {
		eventTypes, err := s.getEventsToEmitForDevicesSubscription(ctx)
		if err != nil {
			return nil, createSubDevicesError(err)
		}

		for _, e := range eventTypes {
			_, err = emitEvent(ctx, e, s.Data(), s.IncrementSequenceNumber, makeDevicesRepresentation([]string{}))
			if err != nil {
				return nil, createSubDevicesError(err)
			}
		}

		if err = s.SetInitialized(ctx); err != nil {
			return nil, createSubDevicesError(err)
		}
	}
	eventHandler, err := s.getEventHandlerForDevicesSubscription(emitEvent)
	if err != nil {
		return nil, createSubDevicesError(err)
	}
	return client.NewDevicesSubscription(ctx, closeEventHandler, eventHandler, s.gwClient)
}

func (s *SubscriptionData) createResourceSubscription(ctx context.Context, emitEvent emitEventFunc, closeEventHandler *closeEventHandler) (Subscription, error) {
	resHandler := resourceSubscriptionHandler{
		subData:   s,
		emitEvent: emitEvent,
	}
	var eventHandler interface{}
	switch {
	case s.data.EventTypes.Has(events.EventType_ResourceChanged):
		eventHandler = &resHandler
	default:
		return nil, fmt.Errorf("createResourceSubscription: unsupported subscription eventypes %+v", s.data.EventTypes)
	}
	return client.NewResourceSubscription(ctx, commands.NewResourceID(s.data.DeviceID, s.data.Href), closeEventHandler, eventHandler, s.gwClient)
}

func (s *SubscriptionData) getEventHandlerForDeviceSubscription(emitEvent emitEventFunc) (interface{}, error) {
	devHandler := deviceSubscriptionHandler{
		subData:   s,
		emitEvent: emitEvent,
	}

	var eventHandler interface{}
	switch {
	case s.data.EventTypes.Has(events.EventType_ResourcesPublished) && s.data.EventTypes.Has(events.EventType_ResourcesUnpublished):
		eventHandler = &devHandler
	case s.data.EventTypes.Has(events.EventType_ResourcesPublished):
		eventHandler = &resourcePublishedHandler{
			h: &devHandler,
		}
	case s.data.EventTypes.Has(events.EventType_ResourcesUnpublished):
		eventHandler = &resourceUnpublishedHandler{
			h: &devHandler,
		}
	default:
		return nil, fmt.Errorf("unsupported subscription eventypes %+v", s.data.EventTypes)
	}
	return eventHandler, nil
}

func (s *SubscriptionData) hasPublishedDevice(ctx context.Context) (bool, error) {
	client, err := s.gwClient.GetResourceLinks(ctx, &pb.GetResourceLinksRequest{DeviceIdFilter: []string{s.data.DeviceID}})
	if err != nil {
		return false, err
	}
	_, err = client.Recv()
	if errors.Is(err, io.EOF) || status.Convert(err).Code() == codes.NotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *SubscriptionData) getEventsToEmitForDeviceSubscription(ctx context.Context) ([]events.EventType, error) {
	hasPublishedDev, err := s.hasPublishedDevice(ctx)
	if err != nil {
		return nil, err
	}
	var eventTypes []events.EventType
	if s.data.EventTypes.Has(events.EventType_ResourcesPublished) && !hasPublishedDev {
		eventTypes = append(eventTypes, events.EventType_ResourcesPublished)
	}
	if s.data.EventTypes.Has(events.EventType_ResourcesUnpublished) {
		eventTypes = append(eventTypes, events.EventType_ResourcesUnpublished)
	}
	return eventTypes, nil
}

func (s *SubscriptionData) createDeviceSubscription(ctx context.Context, emitEvent emitEventFunc, closeEventHandler *closeEventHandler) (Subscription, error) {
	createSubDeviceError := func(err error) error {
		return fmt.Errorf("createDeviceSubscription: %w", err)
	}

	if !s.data.Initialized {
		eventTypes, err := s.getEventsToEmitForDeviceSubscription(ctx)
		if err != nil {
			return nil, createSubDeviceError(err)
		}

		for _, e := range eventTypes {
			_, err := emitEvent(ctx, e, s.Data(), s.IncrementSequenceNumber, makeDevicesRepresentation([]string{}))
			if err != nil {
				return nil, createSubDeviceError(err)
			}
		}

		if err := s.SetInitialized(ctx); err != nil {
			return nil, createSubDeviceError(err)
		}
	}

	eventHandler, err := s.getEventHandlerForDeviceSubscription(emitEvent)
	if err != nil {
		return nil, createSubDeviceError(err)
	}
	return client.NewDeviceSubscription(ctx, s.data.DeviceID, closeEventHandler, eventHandler, s.gwClient)
}

func (s *SubscriptionData) Connect(ctx context.Context, emitEvent emitEventFunc, deleteSub func(ctx context.Context, subID, href string) (store.Subscription, error)) error {
	if s.isRemoved() {
		return errSubscriptionRemoved
	}
	if s.Subscription() != nil {
		return errAlreadyConnected
	}
	h := closeEventHandler{
		ctx:       ctx,
		deleteSub: deleteSub,
		data:      s,
		emitEvent: emitEvent,
	}

	var createSubscriptionFunc func(context.Context, emitEventFunc, *closeEventHandler) (Subscription, error)
	switch s.data.Type {
	case store.Type_Devices:
		createSubscriptionFunc = s.createDevicesSubscription
	case store.Type_Device:
		createSubscriptionFunc = s.createDeviceSubscription
	case store.Type_Resource:
		createSubscriptionFunc = s.createResourceSubscription
	default:
		return fmt.Errorf("unsupported subscription type: %v", store.Type_Device)
	}

	sub, err := createSubscriptionFunc(ctx, emitEvent, &h)
	if err == nil {
		if errA := s.attach(sub, &h); errA != nil {
			// the subscription was removed or connected by another caller while the connection was created
			cancelConnection(sub)
			return errA
		}
		return nil
	}
	if status.Convert(err).Code() == codes.Unauthenticated {
		subToCancel, errSub := deleteSub(ctx, s.data.ID, "")
		if errSub == nil {
			if err2 := cancelSubscription(ctx, emitEvent, subToCancel); err2 != nil {
				log.Errorf("cannot cancel subscription %v: %w", subToCancel.ID, err2)
			}
		}
	}
	return err
}

func (s *SubscriptionData) IncrementSequenceNumber(ctx context.Context) (uint64, error) {
	seqNum, err := s.incrementSubscriptionSequenceNumber(ctx, s.data.ID)
	if err != nil {
		return 0, err
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.data.SequenceNumber = seqNum
	return seqNum, nil
}

func (s *SubscriptionData) SetInitialized(ctx context.Context) error {
	return s.setInitialized(ctx, s.data.ID)
}

type closeEventHandler struct {
	ctx       context.Context
	emitEvent emitEventFunc
	deleteSub func(ctx context.Context, subID, href string) (store.Subscription, error)
	data      *SubscriptionData

	// conn is the attached connection of the handler, closed is set when the connection was closed (both guarded by
	// the mutex of data)
	conn     Subscription
	closed   bool
	rejected bool
}

func (h *closeEventHandler) OnClose() {
	log.Debugf("subscription %+v was closed", h.data.Data())
	// only the connection of the handler is dropped (e.g. a rejected second connection does not drop the attached one)
	h.data.releaseConnection(h)
}

func (h *closeEventHandler) Error(err error) {
	data := h.data.Data()
	log.Errorf("subscription %+v ends with error: %w", data, err)
	if errors.Is(err, context.Canceled) {
		h.data.releaseConnection(h)
		return
	}
	if h.data.isRejected(h) {
		// the error of a rejected second connection is not an error of the subscription
		return
	}
	if strings.Contains(err.Error(), "transport is closing") {
		// the connection is dead, Run connects the subscription again
		cancelConnectionNoWait(h.data.releaseConnection(h), data.ID)
		return
	}
	// the handler runs in the goroutine of the connection: the connection is closed without waiting for it
	cancelConnectionNoWait(h.data.detachRemoved(h), data.ID)
	sub, errSub := h.deleteSub(h.ctx, data.ID, "")
	if errSub == nil {
		if err2 := cancelSubscription(h.ctx, h.emitEvent, sub); err2 != nil {
			log.Errorf("cannot cancel subscription %v: %w", sub.ID, err2)
		}
	}
}
