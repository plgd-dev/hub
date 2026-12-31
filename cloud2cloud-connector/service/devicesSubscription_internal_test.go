package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	testDeviceID1 = "11111111-1111-4111-8111-111111111111"
	testDeviceID2 = "22222222-2222-4222-8222-222222222222"
)

type testSubscriber struct {
	d      *deviceSubscription
	closed atomic.Int32
}

func (s *testSubscriber) Close() error {
	s.closed.Add(1)
	return nil
}

// newTestDevicesSubscription creates subscriptions with subscribers which receive nothing.
func newTestDevicesSubscription(s *Store) *DevicesSubscription {
	c := NewDevicesSubscription(context.Background(), nil, s, nil, nil, nil, 0)
	c.newSubscriber = func(_ context.Context, d *deviceSubscription) (io.Closer, error) {
		return &testSubscriber{d: d}, nil
	}
	return c
}

func (c *DevicesSubscription) testSubscriber(t *testing.T, userID, deviceID string) *testSubscriber {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	d, ok := c.data[getKey(userID, deviceID)]
	require.True(t, ok)
	return d.subscriber.(*testSubscriber)
}

func (c *DevicesSubscription) testLen() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return len(c.data)
}

func addTestDevices(t *testing.T, rh *RequestHandler) (victim1, victim2, attacker *testSubscriber) {
	c := rh.subManager.devicesSubscription
	cloud, ok := rh.store.LoadCloud("cloud")
	require.True(t, ok)
	for _, deviceID := range []string{testDeviceID1, testDeviceID2} {
		require.NoError(t, c.Add(context.Background(), deviceID, newTestLinkedAccount("victimAccount", "victim"), cloud))
	}
	require.NoError(t, c.Add(context.Background(), testDeviceID1, newTestLinkedAccount("attackerAccount", "attacker"), cloud))
	return c.testSubscriber(t, "victim", testDeviceID1), c.testSubscriber(t, "victim", testDeviceID2), c.testSubscriber(t, "attacker", testDeviceID1)
}

func requireClosed(t *testing.T, subs ...*testSubscriber) {
	for _, s := range subs {
		require.Equal(t, int32(1), s.closed.Load())
		require.Error(t, s.d.ctx.Err())
	}
}

func TestDeleteLinkedAccountClosesPendingCommandsSubscriptions(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	victim1, victim2, attacker := addTestDevices(t, rh)

	w := httptest.NewRecorder()
	rh.DeleteLinkedAccount(w, newTestRequest(t, http.MethodDelete, "/api/v1/clouds/cloud/accounts/victimAccount", "victim", nil,
		map[string]string{cloudIDKey: "cloud", accountIDKey: "victimAccount"}))
	require.Equal(t, http.StatusOK, w.Code)

	requireClosed(t, victim1, victim2)
	_, err := c.loadLinkedAccount(victim1.d)
	require.Error(t, err)
	require.Zero(t, attacker.closed.Load())
	require.Equal(t, 1, c.testLen())

	// a caller which still holds the deleted account cannot create the subscription again
	cloud, _ := rh.store.LoadCloud("cloud")
	require.Error(t, c.Add(context.Background(), testDeviceID1, newTestLinkedAccount("victimAccount", "victim"), cloud))
	require.Equal(t, 1, c.testLen())

	// the user links the cloud again
	relinked := newTestLinkedAccount("newAccount", "victim")
	_, _, err = rh.store.LoadOrCreateLinkedAccount(context.Background(), relinked)
	require.NoError(t, err)
	require.NoError(t, c.Add(context.Background(), testDeviceID1, relinked, cloud))
	require.Equal(t, "newAccount", c.testSubscriber(t, "victim", testDeviceID1).d.linkedAccountID)
}

func TestDeleteLinkedCloudClosesPendingCommandsSubscriptions(t *testing.T) {
	rh := newTestRequestHandler(t)
	// no cancel request is sent to the linked cloud
	_, ok := rh.store.PullOutSubscription("sub")
	require.True(t, ok)
	victim1, victim2, attacker := addTestDevices(t, rh)

	w := httptest.NewRecorder()
	rh.DeleteLinkedCloud(w, newTestRequest(t, http.MethodDelete, "/api/v1/clouds/cloud", "creator", nil, map[string]string{cloudIDKey: "cloud"}))
	require.Equal(t, http.StatusOK, w.Code)
	requireClosed(t, victim1, victim2, attacker)
	require.Zero(t, rh.subManager.devicesSubscription.testLen())
}

func TestDevicesSubscriptionDeletedDuringAdd(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	cloud, _ := rh.store.LoadCloud("cloud")
	s := &testSubscriber{}
	c.newSubscriber = func(_ context.Context, d *deviceSubscription) (io.Closer, error) {
		s.d = d
		require.NoError(t, c.DeleteLinkedAccount(d.linkedAccountID))
		return s, nil
	}
	require.NoError(t, c.Add(context.Background(), testDeviceID1, newTestLinkedAccount("victimAccount", "victim"), cloud))
	requireClosed(t, s)
	require.Zero(t, c.testLen())
}

func TestDevicesSubscriptionAddFails(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	cloud, _ := rh.store.LoadCloud("cloud")
	account := newTestLinkedAccount("victimAccount", "victim")

	newSubscriber := c.newSubscriber
	c.newSubscriber = func(context.Context, *deviceSubscription) (io.Closer, error) { return nil, errors.New("test") }
	require.Error(t, c.Add(context.Background(), testDeviceID1, account, cloud))
	require.Zero(t, c.testLen())

	// the next attempt succeeds
	c.newSubscriber = newSubscriber
	require.NoError(t, c.Add(context.Background(), testDeviceID1, account, cloud))
	s := c.testSubscriber(t, "victim", testDeviceID1)

	// a failed Add does not remove the subscription that replaced it
	c.remove(&deviceSubscription{userID: "victim", deviceID: testDeviceID1})
	require.Equal(t, 1, c.testLen())

	require.NoError(t, c.Delete("victim", testDeviceID1))
	requireClosed(t, s)
	require.NoError(t, c.Delete("victim", testDeviceID1))
}

func TestDevicesSubscriptionUsesRefreshedTokens(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	victim, _, _ := addTestDevices(t, rh)

	account, ok := rh.store.LoadLinkedAccount("cloud", "victimAccount")
	require.True(t, ok)
	origin := account.Data.Origin()
	origin.AccessToken = "refreshed"
	account.Data = account.Data.SetOrigin(origin)
	require.NoError(t, rh.store.UpdateLinkedAccount(context.Background(), account))

	current, err := c.loadLinkedAccount(victim.d)
	require.NoError(t, err)
	require.Equal(t, "refreshed", current.Data.Origin().AccessToken.String())
}
