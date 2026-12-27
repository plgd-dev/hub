package service

import (
	"context"
	"errors"
	"testing"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/stretchr/testify/require"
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
	require.False(t, s.attach(c))
	require.Nil(t, s.Subscription())
	err := s.Connect(context.Background(), nil, func(context.Context, string, string) (store.Subscription, error) {
		return store.Subscription{}, nil
	})
	require.ErrorIs(t, err, errSubscriptionRemoved)
}

func TestSubscriptionDataMarkRemovedReturnsConnection(t *testing.T) {
	s := &SubscriptionData{}
	c := &fakeConnection{}
	require.True(t, s.attach(c))
	require.Equal(t, Subscription(c), s.markRemoved())
	cancelConnection(c)
	require.True(t, c.canceled)
}

func TestCloseEventHandlerErrorDoesNotWaitForItsConnection(t *testing.T) {
	s := &SubscriptionData{}
	c := &blockingConnection{}
	require.True(t, s.attach(c))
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
