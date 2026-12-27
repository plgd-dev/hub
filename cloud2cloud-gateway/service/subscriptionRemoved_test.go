package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/mongo"
)

type fakeConnection struct {
	canceled bool
}

func (c *fakeConnection) Cancel() (func(), error) {
	c.canceled = true
	return func() {
		// nothing to wait for
	}, nil
}

func TestSubscriptionDataRemovedNotAttached(t *testing.T) {
	s := &SubscriptionData{}
	c := &fakeConnection{}
	require.Nil(t, s.markRemoved())
	// a connection created after the removal is not attached
	require.ErrorIs(t, s.attach(c, nil), errSubscriptionRemoved)
	require.Nil(t, s.Subscription())
	err := s.Connect(context.Background(), nil, func(context.Context, string, string) (store.Subscription, error) {
		return store.Subscription{}, nil
	})
	require.ErrorIs(t, err, errSubscriptionRemoved)
}

func TestSubscriptionDataMarkRemovedReturnsConnection(t *testing.T) {
	s := &SubscriptionData{}
	c := &fakeConnection{}
	require.NoError(t, s.attach(c, nil))
	require.Equal(t, Subscription(c), s.markRemoved())
	cancelConnection(c)
	require.True(t, c.canceled)
}

func TestCloseEventHandlerErrorDoesNotWaitForItsConnection(t *testing.T) {
	s := &SubscriptionData{}
	c := &blockingConnection{}
	require.NoError(t, s.attach(c, nil))
	var deleted bool
	h := closeEventHandler{
		ctx:  context.Background(),
		data: s,
		emitEvent: func(context.Context, events.EventType, store.Subscription, incrementSubscriptionSequenceNumberFunc, interface{}) (bool, error) {
			return true, nil
		},
		deleteSub: func(context.Context, string, string) (store.Subscription, error) {
			deleted = true
			// the removal finds no connection to wait for
			require.Nil(t, s.markRemoved())
			return store.Subscription{}, nil
		},
	}
	h.Error(errors.New("subscription canceled"))
	require.True(t, deleted)
	require.True(t, c.canceled)
	require.Nil(t, s.Subscription())
	require.True(t, s.isRemoved())
}

// blockingConnection blocks the wait for the connection (the wait from a handler of the connection would never end).
type blockingConnection struct {
	canceled bool
}

func (c *blockingConnection) Cancel() (func(), error) {
	c.canceled = true
	return func() {
		select {}
	}, nil
}

func TestSubscriptionDataSecondConnectionNotAttached(t *testing.T) {
	s := &SubscriptionData{}
	require.NoError(t, s.attach(&fakeConnection{}, nil))
	require.ErrorIs(t, s.attach(&fakeConnection{}, nil), errAlreadyConnected)
}

func TestCloseEventHandlerTransportClosingKeepsSubscription(t *testing.T) {
	s := &SubscriptionData{}
	c := &blockingConnection{}
	h := closeEventHandler{
		ctx:  context.Background(),
		data: s,
		deleteSub: func(context.Context, string, string) (store.Subscription, error) {
			require.FailNow(t, "the subscription must not be removed")
			return store.Subscription{}, nil
		},
	}
	require.NoError(t, s.attach(c, &h))
	h.Error(errors.New("rpc error: code = Unavailable desc = transport is closing"))
	// the subscription is not connected, so Run connects it again
	require.Nil(t, s.Subscription())
	require.False(t, s.isRemoved())
	require.True(t, c.canceled)
}

func TestSubscriptionDataRestore(t *testing.T) {
	s := &SubscriptionData{}
	s.markRemoved()
	s.restore()
	require.False(t, s.isRemoved())
	require.NoError(t, s.attach(&fakeConnection{}, nil))
}

type popFailingStore struct {
	store.Store
	err error
}

func (s *popFailingStore) PopSubscription(context.Context, string) (store.Subscription, error) {
	return store.Subscription{}, s.err
}

func TestPullOutKeepsSubscriptionWhenDeletionFails(t *testing.T) {
	st := &popFailingStore{err: errors.New("store unavailable")}
	m := NewSubscriptionManager(context.Background(), st, nil, time.Second, nil, "")
	m.storeToSubs(store.Subscription{ID: "sub"})
	raw, ok := m.subscriptions.Load("sub")
	require.True(t, ok)
	c := &fakeConnection{}
	require.NoError(t, raw.(*SubscriptionData).attach(c, nil))

	_, err := m.PullOut(context.Background(), "sub", "")
	require.Error(t, err)
	// the subscription stays active, the removal can be retried
	_, ok = m.Load("sub")
	require.True(t, ok)
	require.False(t, c.canceled)
	require.False(t, raw.(*SubscriptionData).isRemoved())

	// the subscription is removed when the record does not exist anymore
	st.err = mongo.ErrNoDocuments
	_, err = m.PullOut(context.Background(), "sub", "")
	require.Error(t, err)
	_, ok = m.Load("sub")
	require.False(t, ok)
	require.True(t, c.canceled)
}

func TestCloseEventHandlerRejectedConnectionKeepsAttached(t *testing.T) {
	s := &SubscriptionData{}
	attached := &fakeConnection{}
	hAttached := &closeEventHandler{data: s}
	require.NoError(t, s.attach(attached, hAttached))
	// a second connection is rejected, its close does not drop the attached connection
	hRejected := &closeEventHandler{data: s}
	require.ErrorIs(t, s.attach(&fakeConnection{}, hRejected), errAlreadyConnected)
	hRejected.OnClose()
	require.Equal(t, Subscription(attached), s.Subscription())
	// the close of the attached connection drops it
	hAttached.OnClose()
	require.Nil(t, s.Subscription())
}

func TestCloseEventHandlerClosedBeforeAttach(t *testing.T) {
	s := &SubscriptionData{}
	h := &closeEventHandler{data: s}
	h.OnClose()
	require.ErrorIs(t, s.attach(&fakeConnection{}, h), errConnectionClosed)
	require.Nil(t, s.Subscription())
}

func TestCloseEventHandlerRejectedConnectionErrorKeepsSubscription(t *testing.T) {
	s := &SubscriptionData{}
	attached := &fakeConnection{}
	require.NoError(t, s.attach(attached, &closeEventHandler{data: s}))
	hRejected := &closeEventHandler{
		data: s,
		deleteSub: func(context.Context, string, string) (store.Subscription, error) {
			require.FailNow(t, "the subscription must not be removed")
			return store.Subscription{}, nil
		},
	}
	require.ErrorIs(t, s.attach(&fakeConnection{}, hRejected), errAlreadyConnected)
	hRejected.Error(errors.New("subscription canceled"))
	require.Equal(t, Subscription(attached), s.Subscription())
	require.False(t, s.isRemoved())
}

type popTimeoutStore struct {
	store.Store
	m  *SubscriptionManager
	id string
}

func (s *popTimeoutStore) PopSubscription(context.Context, string) (store.Subscription, error) {
	// another subscription with the ID is stored meanwhile
	s.m.storeToSubs(store.Subscription{ID: s.id})
	return store.Subscription{}, errors.New("timeout")
}

func TestPullOutRestoreDoesNotReplaceAnotherSubscription(t *testing.T) {
	st := &popTimeoutStore{id: "sub"}
	m := NewSubscriptionManager(context.Background(), st, nil, time.Second, nil, "")
	st.m = m
	m.storeToSubs(store.Subscription{ID: "sub"})
	raw, ok := m.subscriptions.Load("sub")
	require.True(t, ok)
	old := raw.(*SubscriptionData)
	c := &fakeConnection{}
	require.NoError(t, old.attach(c, nil))

	_, err := m.PullOut(context.Background(), "sub", "")
	require.Error(t, err)
	raw, ok = m.subscriptions.Load("sub")
	require.True(t, ok)
	require.NotSame(t, old, raw.(*SubscriptionData))
	// the replaced subscription stays removed and its connection is closed
	require.True(t, old.isRemoved())
	require.True(t, c.canceled)
}
