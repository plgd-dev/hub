package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/plgd-dev/hub/v2/grpc-gateway/pb"
	"github.com/plgd-dev/hub/v2/pkg/log"
	"github.com/plgd-dev/hub/v2/pkg/net/grpc"
	kitSync "github.com/plgd-dev/kit/v2/sync"
	"go.mongodb.org/mongo-driver/mongo"
)

type SubscriptionManager struct {
	ctx               context.Context
	subscriptions     *kitSync.Map
	store             store.Store
	gwClient          pb.GrpcGatewayClient
	reconnectInterval time.Duration
	emitEvent         emitEventFunc
	ownerClaim        string
}

func NewSubscriptionManager(ctx context.Context, store store.Store, gwClient pb.GrpcGatewayClient, reconnectInterval time.Duration, emitEvent emitEventFunc, ownerClaim string) *SubscriptionManager {
	return &SubscriptionManager{
		store:             store,
		reconnectInterval: reconnectInterval,
		subscriptions:     kitSync.NewMap(),
		gwClient:          gwClient,
		ctx:               ctx,
		emitEvent:         emitEvent,
		ownerClaim:        ownerClaim,
	}
}

type subscriptionLoader struct {
	s *SubscriptionManager
}

func (l *subscriptionLoader) Handle(ctx context.Context, iter store.SubscriptionIter) error {
	for {
		var s store.Subscription
		if !iter.Next(ctx, &s) {
			break
		}
		if s.Owner == "" {
			// Subscriptions stored before the owner was recorded: the token was verified when the subscription was
			// created, so the owner is taken from the stored token.
			if owner, err := grpc.ParseOwnerFromJwtToken(l.s.ownerClaim, s.AccessToken); err == nil {
				s.Owner = owner
			}
		}
		l.s.storeToSubs(s)
	}
	err := iter.Err()
	if err != nil && isOnlyInvalidRecords(err) {
		// the other subscriptions are served
		log.Errorf("cannot load subscriptions: %v", err)
		return nil
	}
	return err
}

// isOnlyInvalidRecords checks if all the errors are records that cannot be decoded.
func isOnlyInvalidRecords(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !isOnlyInvalidRecords(e) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, store.ErrInvalidRecord)
}

func (s *SubscriptionManager) LoadSubscriptions() error {
	h := subscriptionLoader{
		s: s,
	}
	err := s.store.LoadSubscriptions(s.ctx, store.SubscriptionQuery{}, &h)
	if err != nil {
		return err
	}
	return nil
}

func (s *SubscriptionManager) storeToSubs(sub store.Subscription) {
	subData := &SubscriptionData{
		data:                                sub,
		incrementSubscriptionSequenceNumber: s.store.IncrementSubscriptionSequenceNumber,
		gwClient:                            s.gwClient,
		setInitialized:                      s.store.SetInitialized,
	}
	s.subscriptions.LoadOrStore(sub.ID, subData)
}

func (s *SubscriptionManager) Connect(id string) error {
	subRaw, ok := s.subscriptions.Load(id)
	if !ok {
		return errors.New("not found")
	}
	sub := subRaw.(*SubscriptionData)
	return sub.Connect(s.connectCtx(sub), s.emitEvent, s.PullOut)
}

// connectCtx returns the context for the connection of the subscription: the gRPC gateway can require the token of the
// subscriber, also for a retried connection.
func (s *SubscriptionManager) connectCtx(sub *SubscriptionData) context.Context {
	if token := sub.Data().AccessToken; token != "" {
		return grpc.CtxWithToken(s.ctx, token)
	}
	return s.ctx
}

func (s *SubscriptionManager) Store(ctx context.Context, sub store.Subscription) error {
	err := s.store.SaveSubscription(ctx, sub)
	if err != nil {
		return err
	}
	s.storeToSubs(sub)
	return nil
}

func (s *SubscriptionManager) Load(id string) (store.Subscription, bool) {
	subDataRaw, ok := s.subscriptions.Load(id)
	if !ok {
		return store.Subscription{}, false
	}
	subData := subDataRaw.(*SubscriptionData)
	data := subData.Data()
	return data, true
}

func cancelSubscription(ctx context.Context, emitEvent emitEventFunc, sub store.Subscription) error {
	_, err := emitEvent(ctx, events.EventType_SubscriptionCanceled, sub, func(_ context.Context) (uint64, error) {
		return sub.SequenceNumber, nil
	}, nil)
	return err
}

func (s *SubscriptionManager) PullOut(ctx context.Context, id, href string) (store.Subscription, error) {
	subDataRaw, ok := s.subscriptions.Load(id)
	if !ok {
		return store.Subscription{}, errSubscriptionNotFound
	}
	if href != "" && subDataRaw.(*SubscriptionData).Data().Href != href {
		return store.Subscription{}, fmt.Errorf("invalid resource(%v) for subscription", href)
	}
	subDataRaw, ok = s.subscriptions.PullOut(id)
	if !ok {
		return store.Subscription{}, errSubscriptionNotFound
	}
	subData := subDataRaw.(*SubscriptionData)
	// a connection created after this point (e.g. by a retry in Run) is closed by Connect
	subscription := subData.markRemoved()
	sub, err := s.store.PopSubscription(ctx, id)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) && s.subscriptionMayBeStored(ctx, id) {
		// the subscription is still stored: it stays active, so the removal can be retried. The removal is reverted
		// before the subscription is available again, so a removal by another request is not reverted.
		conn := subData.restore(func() bool {
			_, loaded := s.subscriptions.LoadOrStore(id, subData)
			return !loaded
		})
		if conn != nil {
			// another subscription with the ID was stored meanwhile: this one stays removed
			cancelConnection(conn)
		}
		return store.Subscription{}, err
	}
	if subscription != nil {
		cancelConnection(subscription)
	}
	if err != nil {
		return store.Subscription{}, err
	}
	return sub, nil
}

const subscriptionCheckTimeout = 10 * time.Second

type subscriptionExistsHandler struct {
	exists bool
}

func (h *subscriptionExistsHandler) Handle(ctx context.Context, iter store.SubscriptionIter) error {
	var sub store.Subscription
	h.exists = iter.Next(ctx, &sub)
	return iter.Err()
}

// subscriptionMayBeStored checks if the record of the subscription still exists after a failed deletion (e.g. the
// record was deleted, but the result was not decoded or the response was lost). It returns true if it cannot be
// determined.
func (s *SubscriptionManager) subscriptionMayBeStored(ctx context.Context, id string) bool {
	// the context of the deletion may already be done (e.g. the client disconnected), so the check uses its own deadline
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subscriptionCheckTimeout)
	defer cancel()
	var h subscriptionExistsHandler
	if err := s.store.LoadSubscriptions(ctx, store.SubscriptionQuery{SubscriptionID: id}, &h); err != nil {
		log.Debugf("cannot check the record of subscription %v: %v", id, err)
		return true
	}
	return h.exists
}

func (s *SubscriptionManager) DumpNotConnectedSubscriptionDatas() map[string]*SubscriptionData {
	all := make(map[string]*SubscriptionData)
	s.subscriptions.Range(func(key, resourceI interface{}) bool {
		all[key.(string)] = resourceI.(*SubscriptionData)
		return true
	})
	// the lock of a subscription is not taken under the lock of the map: PullOut stores a subscription to the map under
	// the lock of the subscription
	out := make(map[string]*SubscriptionData)
	for key, subData := range all {
		if subData.Subscription() == nil {
			out[key] = subData
		}
	}
	return out
}

func (s *SubscriptionManager) Run() {
	for {
		var wg sync.WaitGroup
		for _, task := range s.DumpNotConnectedSubscriptionDatas() {
			wg.Add(1)
			go func(subData *SubscriptionData) {
				defer wg.Done()
				err := subData.Connect(s.connectCtx(subData), s.emitEvent, s.PullOut)
				if err != nil {
					log.Errorf("cannot connect %+v: %w", subData.Data(), err)
				}
			}(task)
		}
		wg.Wait()
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(s.reconnectInterval):
		}
	}
}
