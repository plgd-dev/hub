package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	grpcClient "github.com/plgd-dev/hub/v2/grpc-gateway/client"
	kitNetGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	raEvents "github.com/plgd-dev/hub/v2/resource-aggregate/events"
	raService "github.com/plgd-dev/hub/v2/resource-aggregate/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	testDeviceID1 = "11111111-1111-4111-8111-111111111111"
	testDeviceID2 = "22222222-2222-4222-8222-222222222222"
)

type testSubscriber struct {
	d      *deviceSubscription
	ctxErr func() error // error of the context of the subscription
	closed atomic.Int32
}

func (s *testSubscriber) Close() error {
	s.closed.Add(1)
	return nil
}

// newTestDevicesSubscription creates subscriptions with subscribers which receive nothing.
func newTestDevicesSubscription(s *Store) *DevicesSubscription {
	c := NewDevicesSubscription(context.Background(), nil, s, nil, nil, nil, 0)
	c.newSubscriber = func(_, subCtx context.Context, d *deviceSubscription) (io.Closer, error) {
		return &testSubscriber{d: d, ctxErr: subCtx.Err}, nil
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
		require.Error(t, s.ctxErr())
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
	c.newSubscriber = func(_, subCtx context.Context, d *deviceSubscription) (io.Closer, error) {
		s.d, s.ctxErr = d, subCtx.Err
		require.NoError(t, c.DeleteLinkedAccounts(d.linkedAccountID))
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
	c.newSubscriber = func(context.Context, context.Context, *deviceSubscription) (io.Closer, error) {
		return nil, errors.New("test")
	}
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

// confirmRAClient keeps the tokens used to confirm updates.
type confirmRAClient struct {
	raService.ResourceAggregateClient
	tokens []string
	err    error
}

func (c *confirmRAClient) ConfirmResourceUpdate(ctx context.Context, _ *commands.ConfirmResourceUpdateRequest, _ ...grpc.CallOption) (*commands.ConfirmResourceUpdateResponse, error) {
	if err := errors.Join(ctx.Err(), c.err); err != nil {
		return nil, err
	}
	token, err := kitNetGrpc.TokenFromOutgoingMD(ctx)
	if err != nil {
		return nil, err
	}
	c.tokens = append(c.tokens, token)
	return &commands.ConfirmResourceUpdateResponse{}, nil
}

func TestDevicesSubscriptionOperations(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	raClient := &confirmRAClient{}
	c.raClient = raClient
	c.tracerProvider = noop.NewTracerProvider()
	victim, _, _ := addTestDevices(t, rh)
	d := victim.d

	var targetTokens []string
	var onRequest func()
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		targetTokens = append(targetTokens, r.Header.Get(AuthorizationHeader))
		if onRequest != nil {
			onRequest()
		}
	}))
	defer target.Close()
	d.linkedCloud.Endpoint.URL = target.URL

	subCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.cancel = cancel
	ops := c.newOperations(subCtx, d)
	event := &raEvents.ResourceUpdatePending{ResourceId: commands.NewResourceID(testDeviceID1, "/light"), Content: &commands.Content{}}
	ctxToken := func() string {
		ctx, cancel := ops.GetContext()
		defer cancel()
		token, err := kitNetGrpc.TokenFromOutgoingMD(ctx)
		require.NoError(t, err)
		return token
	}
	require.NoError(t, ops.UpdateResource(context.Background(), event))
	require.Equal(t, testOriginAccessToken, ctxToken())

	// refreshed tokens are used by the existing subscription
	account, ok := rh.store.LoadLinkedAccount("cloud", "victimAccount")
	require.True(t, ok)
	origin, targetToken := account.Data.Origin(), account.Data.Target()
	origin.AccessToken, targetToken.AccessToken = "new-origin", "new-target"
	account.Data = account.Data.SetOrigin(origin).SetTarget(targetToken)
	require.NoError(t, rh.store.UpdateLinkedAccount(context.Background(), account))
	require.NoError(t, ops.UpdateResource(context.Background(), event))
	require.Equal(t, "new-origin", ctxToken())
	require.Equal(t, []string{testOriginAccessToken, "new-origin"}, raClient.tokens)
	require.Equal(t, []string{AuthorizationBearerPrefix + testTargetAccessToken, AuthorizationBearerPrefix + "new-target"}, targetTokens)

	// only a command which failed temporarily is delivered again
	for code, retry := range map[codes.Code]bool{codes.Unauthenticated: true, codes.Unavailable: true, codes.InvalidArgument: false, codes.ResourceExhausted: false} {
		raClient.err = status.Error(code, "test")
		err := ops.UpdateResource(context.Background(), event)
		require.Error(t, err)
		require.Equal(t, retry, errors.Is(err, grpcClient.ErrRetryCommand), code)
	}
	raClient.err = nil
	targetTokens = nil

	// a command in progress is not confirmed after the subscription is closed
	onRequest = func() {
		_, err := rh.store.PullOutLinkedAccount(context.Background(), "cloud", "victimAccount")
		assert.NoError(t, err)
		assert.NoError(t, c.DeleteLinkedAccounts("victimAccount"))
	}
	err := ops.UpdateResource(context.Background(), event)
	require.Error(t, err)
	require.NotErrorIs(t, err, grpcClient.ErrRetryCommand)
	require.Len(t, raClient.tokens, 2)
	// and new commands are not sent
	require.Error(t, ops.UpdateResource(context.Background(), event))
	require.Len(t, targetTokens, 1)
}
