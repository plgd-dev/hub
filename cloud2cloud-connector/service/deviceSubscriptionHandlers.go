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

// confirmRetryTimeout limits how long the confirmation of a command is repeated.
const confirmRetryTimeout = 15 * time.Minute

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
	provider          tokenRefresher
	tracerProvider    trace.TracerProvider
	// newSubscriber creates the subscriber of the subscription (replaced in tests). The subCtx is canceled when the
	// subscription is closed.
	newSubscriber func(ctx, subCtx context.Context, d *deviceSubscription) (io.Closer, error)

	mutex sync.Mutex
	data  map[string]*deviceSubscription // [userID.deviceID]
}

func NewDevicesSubscription(ctx context.Context, tracerProvider trace.TracerProvider, store *Store, rdClient pb.GrpcGatewayClient, raClient raService.ResourceAggregateClient, subscriber *subscriber.Subscriber, reconnectInterval time.Duration, provider tokenRefresher) *DevicesSubscription {
	c := &DevicesSubscription{
		data:              make(map[string]*deviceSubscription),
		store:             store,
		rdClient:          rdClient,
		raClient:          raClient,
		reconnectInterval: reconnectInterval,
		provider:          provider,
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

// loadValidLinkedAccount returns the linked account of the subscription and refreshes its tokens if the origin token, or
// the target token when it is needed, is expired. When the refresh fails, the account is returned with its current tokens:
// a request to the hub is refused and repeated, a command for the linked cloud is confirmed as unauthorized.
func (c *DevicesSubscription) loadValidLinkedAccount(ctx context.Context, d *deviceSubscription, needTarget bool) (store.LinkedAccount, error) {
	linkedAccount, err := c.loadLinkedAccount(d)
	if err != nil {
		return store.LinkedAccount{}, err
	}
	valid := linkedAccount.Data.Origin().IsValidAccessToken() && (!needTarget || linkedAccount.Data.Target().IsValidAccessToken())
	// refreshed tokens which are only in the memory are stored by the next refresh
	if valid && !c.store.needStoreTokens(linkedAccount.LinkedCloudID, linkedAccount.ID, c.reconnectInterval) {
		return linkedAccount, nil
	}
	// all devices of the linked account use the same tokens, so a failed attempt is not repeated by each of them
	r := tokensRefresher{provider: c.provider, store: c.store, tracerProvider: c.tracerProvider}
	refreshed, err := r.refresh(ctx, linkedAccount, d.linkedCloud, refreshOptions{backoff: c.reconnectInterval, originOnly: !needTarget})
	if err == nil {
		return refreshed, nil
	}
	log.Errorf("cannot refresh tokens for pending commands of device %v: %w", d.deviceID, err)
	return c.loadLinkedAccount(d)
}

// isTemporaryError returns true when the confirmation can succeed later, e.g. after the token is refreshed.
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

// confirmCommand sends the result of a processed pending command to the resource aggregate. It can be called repeatedly.
type confirmCommand = func(ctx context.Context, linkedAccount store.LinkedAccount) error

// processCommand processes a pending command with the current linked account and confirms its result. The processing is
// canceled when the subscription is closed (subCtx). The subscription sends the command to the linked cloud only once: after
// a temporary error only the confirmation is repeated, without blocking other commands.
func (c *DevicesSubscription) processCommand(ctx, subCtx context.Context, d *deviceSubscription, process func(ctx context.Context, linkedAccount store.LinkedAccount) confirmCommand) error {
	processCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(subCtx, cancel)
	defer stop()
	linkedAccount, err := c.loadValidLinkedAccount(processCtx, d, true)
	if err != nil {
		return err
	}
	confirm := process(processCtx, linkedAccount)
	err = c.confirmCommand(processCtx, d, confirm)
	if !isTemporaryError(err) || subCtx.Err() != nil {
		return err
	}
	log.Debugf("confirmation of the command of device %v will be repeated: %v", d.deviceID, err)
	go func() {
		// ctx can be canceled when the handler returns
		retryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), confirmRetryTimeout)
		defer cancel()
		stop := context.AfterFunc(subCtx, cancel)
		defer stop()
		if err := c.retryConfirmCommand(retryCtx, d, confirm); err != nil && subCtx.Err() == nil {
			log.Errorf("cannot confirm command of device %v: %w", d.deviceID, err)
		}
	}()
	return nil
}

// confirmCommand confirms the command with the current token of the linked account.
func (c *DevicesSubscription) confirmCommand(ctx context.Context, d *deviceSubscription, confirm confirmCommand) error {
	linkedAccount, err := c.loadValidLinkedAccount(ctx, d, false)
	if err != nil {
		return err
	}
	return confirm(ctx, linkedAccount)
}

// retryConfirmCommand repeats the confirmation until it succeeds or fails permanently. The resource aggregate refuses the
// confirmation of a canceled or already confirmed command, which is a permanent error.
func (c *DevicesSubscription) retryConfirmCommand(ctx context.Context, d *deviceSubscription, confirm confirmCommand) error {
	ticker := time.NewTicker(c.reconnectInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if err := c.confirmCommand(ctx, d, confirm); !isTemporaryError(err) {
			return err
		}
	}
}

func (c *DevicesSubscription) newOperations(subCtx context.Context, d *deviceSubscription) deviceSubscriptionHandlers {
	return deviceSubscriptionHandlers{
		onResourceUpdatePending: func(ctx context.Context, val *raEvents.ResourceUpdatePending) error {
			return c.processCommand(ctx, subCtx, d, func(ctx context.Context, linkedAccount store.LinkedAccount) confirmCommand {
				return updateResource(ctx, c.tracerProvider, c.raClient, val, linkedAccount, d.linkedCloud)
			})
		},
		onResourceRetrievePending: func(ctx context.Context, val *raEvents.ResourceRetrievePending) error {
			return c.processCommand(ctx, subCtx, d, func(ctx context.Context, linkedAccount store.LinkedAccount) confirmCommand {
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
			if linkedAccount, err := c.loadValidLinkedAccount(subCtx, d, false); err == nil {
				token = linkedAccount.Data.Origin().AccessToken.String()
			}
			return context.WithCancel(kitNetGrpc.CtxWithToken(subCtx, token))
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
	deviceSubscriber.SubscribeToPendingCommands(ctx, grpcClient.NewDeviceSubscriptionHandlers(operations))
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
