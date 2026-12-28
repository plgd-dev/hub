package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/stretchr/testify/require"
)

type errSubscriptionIter struct {
	subscriptionIter
	err error
}

func (it *errSubscriptionIter) Err() error {
	return it.err
}

func TestSubscriptionLoaderSkipsInvalidRecords(t *testing.T) {
	m := NewSubscriptionManager(context.Background(), &popFailingStore{}, nil, time.Second, nil, "")
	l := subscriptionLoader{s: m}
	// the form of the errors reported by the mongodb iterator
	decodeErr := errors.New("cannot decode")
	invalid := errors.Join(fmt.Errorf("%w %v: %v", store.ErrInvalidRecord, "a", decodeErr), fmt.Errorf("%w %v: %v", store.ErrInvalidRecord, "b", decodeErr))
	it := &errSubscriptionIter{subscriptionIter: subscriptionIter{subs: []store.Subscription{{ID: "sub"}}}, err: errors.Join(nil, invalid)}
	// records that cannot be decoded do not stop the loading of the other subscriptions
	require.NoError(t, l.Handle(context.Background(), it))
	_, ok := m.Load("sub")
	require.True(t, ok)

	// other errors fail the loading
	it = &errSubscriptionIter{err: errors.Join(errors.New("cursor"), invalid)}
	require.Error(t, l.Handle(context.Background(), it))
}
