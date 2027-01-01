package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	grpcClient "github.com/plgd-dev/hub/v2/grpc-gateway/client"
	"github.com/plgd-dev/hub/v2/grpc-gateway/pb"
	"github.com/plgd-dev/hub/v2/pkg/log"
	kitNetGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	pkgTime "github.com/plgd-dev/hub/v2/pkg/time"
	"github.com/plgd-dev/hub/v2/resource-aggregate/cqrs/eventbus/nats/subscriber"
	raEvents "github.com/plgd-dev/hub/v2/resource-aggregate/events"
	raService "github.com/plgd-dev/hub/v2/resource-aggregate/service"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const NOT_SUPPORTED_ERR = "not supported"

type deviceSubscriptionHandlers struct {
	onResourceUpdatePending   func(ctx context.Context, val *raEvents.ResourceUpdatePending) error
	onResourceRetrievePending func(ctx context.Context, val *raEvents.ResourceRetrievePending) error
	onError                   func(err error)
	getContext                func() (context.Context, context.CancelFunc)
}

func (h deviceSubscriptionHandlers) GetContext() (context.Context, context.CancelFunc) {
	return h.getContext()
}

func (h deviceSubscriptionHandlers) UpdateResource(ctx context.Context, event *raEvents.ResourceUpdatePending) error {
	return h.onResourceUpdatePending(ctx, event)
}

func (h deviceSubscriptionHandlers) RetrieveResource(ctx context.Context, event *raEvents.ResourceRetrievePending) error {
	return h.onResourceRetrievePending(ctx, event)
}

func (h deviceSubscriptionHandlers) DeleteResource(context.Context, *raEvents.ResourceDeletePending) error {
	return errors.New(NOT_SUPPORTED_ERR)
}

func (h deviceSubscriptionHandlers) CreateResource(context.Context, *raEvents.ResourceCreatePending) error {
	return errors.New(NOT_SUPPORTED_ERR)
}

func (h deviceSubscriptionHandlers) UpdateDeviceMetadata(context.Context, *raEvents.DeviceMetadataUpdatePending) error {
	return errors.New(NOT_SUPPORTED_ERR)
}

func (h deviceSubscriptionHandlers) OnDeviceSubscriberReconnectError(err error) {
	h.onError(err)
}

// deviceSubscription is a subscription to the pending commands of a device. It belongs to the linked account that
// created it.
type deviceSubscription struct {
	linkedCloud     store.LinkedCloud
	linkedAccountID string
	userID          string
	deviceID        string

	cancel context.CancelFunc // cancels the context of the subscription

	mutex      sync.Mutex
	closed     bool
	subscriber io.Closer
}

func (d *deviceSubscription) key() string {
	return getKey(d.userID, d.deviceID)
}

// setSubscriber sets the subscriber of the subscription. The subscriber is closed if the subscription was closed
// while the subscriber was being created.
func (d *deviceSubscription) setSubscriber(s io.Closer) error {
	d.mutex.Lock()
	if !d.closed {
		d.subscriber = s
		d.mutex.Unlock()
		return nil
	}
	d.mutex.Unlock()
	return s.Close()
}

func (d *deviceSubscription) Close() error {
	d.mutex.Lock()
	if d.closed {
		d.mutex.Unlock()
		return nil
	}
	d.closed = true
	s := d.subscriber
	d.mutex.Unlock()
	d.cancel()
	if s == nil {
		return nil
	}
	return s.Close()
}

type DevicesSubscription struct {
	ctx               context.Context
	store             *Store
	rdClient          pb.GrpcGatewayClient
	raClient          raService.ResourceAggregateClient
	subscriber        *subscriber.Subscriber
	reconnectInterval time.Duration
	tracerProvider    trace.TracerProvider
	// newSubscriber creates the subscriber of the subscription (replaced in tests). The subCtx is canceled when the
	// subscription is closed.
	newSubscriber func(ctx, subCtx context.Context, d *deviceSubscription) (io.Closer, error)

	mutex sync.Mutex
	data  map[string]*deviceSubscription // [userID.deviceID]
}

func NewDevicesSubscription(ctx context.Context, tracerProvider trace.TracerProvider, store *Store, rdClient pb.GrpcGatewayClient, raClient raService.ResourceAggregateClient, subscriber *subscriber.Subscriber, reconnectInterval time.Duration) *DevicesSubscription {
	c := &DevicesSubscription{
		data:              make(map[string]*deviceSubscription),
		store:             store,
		rdClient:          rdClient,
		raClient:          raClient,
		reconnectInterval: reconnectInterval,
		ctx:               ctx,
		subscriber:        subscriber,
		tracerProvider:    tracerProvider,
	}
	c.newSubscriber = c.newDeviceSubscriber
	return c
}

func getKey(userID, deviceID string) string {
	return userID + "." + deviceID
}

// validateDeviceSubscription checks that the device ID and the owner can be used to build the subject of the subscription.
func validateDeviceSubscription(deviceID, owner string) error {
	if err := validateDeviceID(deviceID); err != nil {
		return err
	}
	if owner == "" || owner == "*" {
		return fmt.Errorf("invalid owner %q", owner)
	}
	return nil
}

// validateDeviceID checks that the device ID received from a linked cloud is a valid non-nil UUID.
func validateDeviceID(deviceID string) error {
	id, err := uuid.Parse(deviceID)
	if err != nil {
		return fmt.Errorf("invalid device ID %q: %w", deviceID, err)
	}
	if id == uuid.Nil || !strings.EqualFold(id.String(), deviceID) {
		return fmt.Errorf("invalid device ID %q", deviceID)
	}
	return nil
}

// loadLinkedAccount returns the linked account of the subscription with the current tokens. It fails when the linked
// account or its cloud was deleted.
func (c *DevicesSubscription) loadLinkedAccount(d *deviceSubscription) (store.LinkedAccount, error) {
	linkedAccount, ok := c.store.LoadLinkedAccount(d.linkedCloud.ID, d.linkedAccountID)
	if !ok {
		return store.LinkedAccount{}, fmt.Errorf("linked account %v not found", d.linkedAccountID)
	}
	return linkedAccount, nil
}

// isTemporaryError returns true when the command can succeed later, e.g. after the token is refreshed.
func isTemporaryError(err error) bool {
	var grpcStatus interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &grpcStatus) {
		return false
	}
	switch grpcStatus.GRPCStatus().Code() {
	case codes.Unavailable, codes.Unauthenticated, codes.DeadlineExceeded, codes.Aborted, codes.Internal:
		return true
	default:
		return false
	}
}

// withLinkedAccount processes a pending command with the current linked account. The processing is canceled when the
// subscription is closed (subCtx). The command is delivered again after a temporary error.
func (c *DevicesSubscription) withLinkedAccount(ctx, subCtx context.Context, d *deviceSubscription, process func(ctx context.Context, linkedAccount store.LinkedAccount) error) error {
	linkedAccount, err := c.loadLinkedAccount(d)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(subCtx, cancel)
	defer stop()
	err = process(ctx, linkedAccount)
	if isTemporaryError(err) {
		return fmt.Errorf("%w: %w", grpcClient.ErrRetryCommand, err)
	}
	return err
}

func (c *DevicesSubscription) newOperations(subCtx context.Context, d *deviceSubscription) deviceSubscriptionHandlers {
	return deviceSubscriptionHandlers{
		onResourceUpdatePending: func(ctx context.Context, val *raEvents.ResourceUpdatePending) error {
			return c.withLinkedAccount(ctx, subCtx, d, func(ctx context.Context, linkedAccount store.LinkedAccount) error {
				return updateResource(ctx, c.tracerProvider, c.raClient, val, linkedAccount, d.linkedCloud)
			})
		},
		onResourceRetrievePending: func(ctx context.Context, val *raEvents.ResourceRetrievePending) error {
			return c.withLinkedAccount(ctx, subCtx, d, func(ctx context.Context, linkedAccount store.LinkedAccount) error {
				return retrieveResource(ctx, c.tracerProvider, c.raClient, val, linkedAccount, d.linkedCloud)
			})
		},
		onError: func(err error) {
			if subCtx.Err() != nil {
				// the subscription is being closed
				return
			}
			// the subscriber stays subscribed and loads the pending commands again
			log.Errorf("cannot process pending commands of device %v: %w", d.deviceID, err)
		},
		getContext: func() (context.Context, context.CancelFunc) {
			// without a token the request is refused
			var token string
			if linkedAccount, err := c.loadLinkedAccount(d); err == nil {
				token = linkedAccount.Data.Origin().AccessToken.String()
			}
			return kitNetGrpc.CtxWithToken(subCtx, token), func() {
				// no-op
			}
		},
	}
}

func (c *DevicesSubscription) newDeviceSubscriber(ctx, subCtx context.Context, d *deviceSubscription) (io.Closer, error) {
	operations := c.newOperations(subCtx, d)
	deviceSubscriber, err := grpcClient.NewDeviceSubscriber(operations.GetContext, d.userID, d.deviceID, func() func() (when time.Time, err error) {
		var count uint64
		delayFn := pkgTime.GetRandomDelayGenerator(c.reconnectInterval / 4)
		return func() (when time.Time, err error) {
			count++
			next := time.Now().Add(c.reconnectInterval + delayFn())
			log.Debugf("next iteration %v of retrying reconnect to grpc-client for deviceID %v will be at %v", count, d.deviceID, next)
			return next, nil
		}
	}, c.rdClient, c.subscriber, c.tracerProvider)
	if err != nil {
		return nil, err
	}
	deviceSubscriber.SubscribeToPendingCommands(ctx, grpcClient.NewDeviceSubscriptionHandlersWithRetry(operations))
	return deviceSubscriber, nil
}

// remove removes the subscription unless it was already replaced by another one.
func (c *DevicesSubscription) remove(d *deviceSubscription) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.data[d.key()] == d {
		delete(c.data, d.key())
	}
}

// Add subscribes to the pending commands of the device, unless the user is already subscribed to them.
func (c *DevicesSubscription) Add(ctx context.Context, deviceID string, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) error {
	if err := validateDeviceSubscription(deviceID, linkedAccount.UserID); err != nil {
		return fmt.Errorf("cannot create device pending subscription: %w", err)
	}
	d := &deviceSubscription{
		linkedCloud:     linkedCloud,
		linkedAccountID: linkedAccount.ID,
		userID:          linkedAccount.UserID,
		deviceID:        deviceID,
	}
	c.mutex.Lock()
	if _, ok := c.data[d.key()]; ok {
		c.mutex.Unlock()
		return nil
	}
	subCtx, cancel := context.WithCancel(c.ctx)
	d.cancel = cancel
	c.data[d.key()] = d
	c.mutex.Unlock()

	// The caller can hold a linked account that was deleted meanwhile. The account is checked after the subscription
	// is stored: if it is deleted later, DeleteLinkedAccounts finds the subscription.
	_, err := c.loadLinkedAccount(d)
	var s io.Closer
	if err == nil {
		s, err = c.newSubscriber(ctx, subCtx, d)
	}
	if err != nil {
		c.remove(d)
		d.cancel()
		return fmt.Errorf("cannot create device %v pending subscription: %w", deviceID, err)
	}
	return d.setSubscriber(s)
}

func (c *DevicesSubscription) Delete(userID, deviceID string) error {
	key := getKey(userID, deviceID)
	c.mutex.Lock()
	d, ok := c.data[key]
	delete(c.data, key)
	c.mutex.Unlock()
	if !ok {
		return nil
	}
	return d.Close()
}

// DeleteLinkedAccounts closes all subscriptions created by the linked accounts. The linked accounts must be removed
// from the store before, otherwise their subscriptions can be created again.
func (c *DevicesSubscription) DeleteLinkedAccounts(linkedAccountIDs ...string) error {
	var subs []*deviceSubscription
	c.mutex.Lock()
	for key, d := range c.data {
		if slices.Contains(linkedAccountIDs, d.linkedAccountID) {
			subs = append(subs, d)
			delete(c.data, key)
		}
	}
	c.mutex.Unlock()
	// closing can wait for the response of the event bus
	errs := make([]error, len(subs))
	var wg sync.WaitGroup
	for i, d := range subs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.Close(); err != nil {
				errs[i] = fmt.Errorf("cannot close device %v pending subscription: %w", d.deviceID, err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}
