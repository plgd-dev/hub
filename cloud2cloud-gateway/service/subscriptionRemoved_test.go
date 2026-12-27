package service

import (
	"context"
	"testing"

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
