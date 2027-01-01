package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	kitNetGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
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

type refreshFunc func(ctx context.Context, refreshToken string) (*oauth2.Token, error)

func (f refreshFunc) Refresh(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	return f(ctx, refreshToken)
}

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
	c := NewDevicesSubscription(context.Background(), nil, s, nil, nil, nil, 0, nil)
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
	mutex    sync.Mutex
	tokens   []string
	attempts int
	errs     []error // errors returned by the next calls
}

func (c *confirmRAClient) setErrors(errs ...error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.attempts = 0
	c.errs = errs
}

func (c *confirmRAClient) getAttempts() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.attempts
}

func (c *confirmRAClient) ConfirmResourceUpdate(ctx context.Context, _ *commands.ConfirmResourceUpdateRequest, _ ...grpc.CallOption) (*commands.ConfirmResourceUpdateResponse, error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.attempts++
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(c.errs) > 0 {
		err := c.errs[0]
		c.errs = c.errs[1:]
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

	// a permanent error is not repeated
	c.reconnectInterval = time.Millisecond
	targetTokens = nil
	for _, code := range []codes.Code{codes.InvalidArgument, codes.ResourceExhausted} {
		raClient.setErrors(status.Error(code, "test"))
		require.Error(t, ops.UpdateResource(context.Background(), event))
		require.Equal(t, 1, raClient.getAttempts())
	}
	require.Len(t, targetTokens, 2)

	// only the confirmation is repeated after a temporary error
	targetTokens = nil
	cmdCtx, cancelCmd := context.WithCancel(context.Background())
	raClient.setErrors(status.Error(codes.Unauthenticated, "test"), status.Error(codes.Unavailable, "test"))
	require.NoError(t, ops.UpdateResource(cmdCtx, event))
	cancelCmd() // like the context of the loaded pending commands
	require.Eventually(t, func() bool { return raClient.getAttempts() == 3 }, 5*time.Second, time.Millisecond)
	require.Never(t, func() bool { return raClient.getAttempts() > 3 }, 50*time.Millisecond, 5*time.Millisecond)
	require.Len(t, raClient.tokens, 3)
	require.Len(t, targetTokens, 1)

	// the repeating ends when the command does not exist anymore
	raClient.setErrors(status.Error(codes.Unavailable, "test"), status.Error(codes.InvalidArgument, "canceled"))
	require.NoError(t, ops.UpdateResource(context.Background(), event))
	require.Eventually(t, func() bool { return raClient.getAttempts() == 2 }, 5*time.Second, time.Millisecond)
	require.Never(t, func() bool { return raClient.getAttempts() > 2 }, 50*time.Millisecond, 5*time.Millisecond)
	raClient.setErrors()
	targetTokens = nil

	// a command in progress is not confirmed after the subscription is closed
	onRequest = func() {
		_, err := rh.store.PullOutLinkedAccount(context.Background(), "cloud", "victimAccount")
		assert.NoError(t, err)
		assert.NoError(t, c.DeleteLinkedAccounts("victimAccount"))
	}
	require.Error(t, ops.UpdateResource(context.Background(), event))
	require.Len(t, raClient.tokens, 3)
	require.Zero(t, raClient.getAttempts())
	// and new commands are not sent
	require.Error(t, ops.UpdateResource(context.Background(), event))
	require.Len(t, targetTokens, 1)
}

func TestDevicesSubscriptionCloseStopsConfirmation(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	c.reconnectInterval = time.Millisecond
	victim, _, _ := addTestDevices(t, rh)
	subCtx, cancel := context.WithCancel(context.Background())
	victim.d.cancel = cancel
	ctx, cancelCtx := context.WithCancel(context.Background())
	defer cancelCtx()

	var attempts atomic.Int32
	process := func(context.Context, store.LinkedAccount) confirmCommand {
		return func(context.Context, store.LinkedAccount) error {
			attempts.Add(1)
			return status.Error(codes.Unavailable, "test")
		}
	}
	require.NoError(t, c.processCommand(ctx, subCtx, victim.d, process))
	require.Eventually(t, func() bool { return attempts.Load() > 2 }, 5*time.Second, time.Millisecond)
	require.NoError(t, victim.d.Close())
	time.Sleep(20 * time.Millisecond)
	stopped := attempts.Load()
	require.Never(t, func() bool { return attempts.Load() != stopped }, 50*time.Millisecond, 5*time.Millisecond)
}

func TestDevicesSubscriptionRefreshesExpiredTokens(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	c.reconnectInterval = time.Millisecond
	c.tracerProvider = noop.NewTracerProvider()
	victim, _, _ := addTestDevices(t, rh)
	expireOrigin := func() {
		account, ok := rh.store.LoadLinkedAccount("cloud", "victimAccount")
		require.True(t, ok)
		account.Data = account.Data.SetOrigin(expire(account.Data.Origin()))
		require.NoError(t, rh.store.UpdateLinkedAccount(context.Background(), account))
	}
	confirmed := make(chan string, 1)
	process := func(context.Context, store.LinkedAccount) confirmCommand {
		return func(_ context.Context, linkedAccount store.LinkedAccount) error {
			if !linkedAccount.Data.Origin().IsValidAccessToken() {
				return status.Error(codes.Unauthenticated, "expired")
			}
			confirmed <- linkedAccount.Data.Origin().AccessToken.String()
			return nil
		}
	}

	// the refresh fails first, so the confirmation is repeated until the token is refreshed
	var refreshes atomic.Int32
	c.provider = refreshFunc(func(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
		if refreshes.Add(1) < 4 {
			return nil, errors.New("not available")
		}
		return (&testOriginProvider{}).Refresh(ctx, refreshToken)
	})
	expireOrigin()
	require.NoError(t, c.processCommand(context.Background(), context.Background(), victim.d, process))
	select {
	case token := <-confirmed:
		require.Equal(t, "new-origin", token)
	case <-time.After(5 * time.Second):
		require.Fail(t, "not confirmed")
	}

	// loading of the pending commands refreshes the token too
	expireOrigin()
	ctx, cancel := c.newOperations(context.Background(), victim.d).GetContext()
	defer cancel()
	token, err := kitNetGrpc.TokenFromOutgoingMD(ctx)
	require.NoError(t, err)
	require.Equal(t, "new-origin", token)
	require.Equal(t, int32(5), refreshes.Load())
}

func TestRefreshTokensBackoff(t *testing.T) {
	rh := newTestRequestHandler(t)
	c := rh.subManager.devicesSubscription
	c.reconnectInterval = time.Hour
	c.tracerProvider = noop.NewTracerProvider()
	victim1, victim2, _ := addTestDevices(t, rh)
	var refreshes atomic.Int32
	c.provider = refreshFunc(func(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
		if refreshes.Add(1) == 1 {
			return nil, errors.New("not available")
		}
		return (&testOriginProvider{}).Refresh(ctx, refreshToken)
	})
	account, ok := rh.store.LoadLinkedAccount("cloud", "victimAccount")
	require.True(t, ok)

	// an expired target token is not refreshed when only the origin token is needed
	valid := account.Data
	account.Data = valid.SetTarget(expire(valid.Target()))
	require.NoError(t, rh.store.UpdateLinkedAccount(context.Background(), account))
	loaded, err := c.loadValidLinkedAccount(context.Background(), victim1.d, false)
	require.NoError(t, err)
	require.False(t, loaded.Data.Target().IsValidAccessToken())

	// a failed refresh is not repeated by the other devices of the account
	account.Data = valid.SetOrigin(expire(valid.Origin()))
	require.NoError(t, rh.store.UpdateLinkedAccount(context.Background(), account))
	for _, s := range []*testSubscriber{victim1, victim2, victim1} {
		loaded, err = c.loadValidLinkedAccount(context.Background(), s.d, false)
		require.NoError(t, err)
		require.False(t, loaded.Data.Origin().IsValidAccessToken())
	}
	require.Equal(t, int32(1), refreshes.Load())

	// other callers try it immediately
	loaded, err = refreshTokens(context.Background(), c.tracerProvider, account, victim1.d.linkedCloud, c.provider, rh.store)
	require.NoError(t, err)
	require.True(t, loaded.Data.Origin().IsValidAccessToken())
}

func TestStoreWaitsForRefreshes(t *testing.T) {
	rh := newTestRequestHandler(t)
	_, unlock, err := rh.store.lockLinkedAccountTokens(context.Background(), "cloud", "victimAccount")
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rh.store.waitForRefreshes()
	}()
	select {
	case <-done:
		require.Fail(t, "the refresh is still running")
	case <-time.After(20 * time.Millisecond):
	}
	unlock()
	<-done
}

func TestPendingCommandsStoreRefreshedTokens(t *testing.T) {
	rh := newTestRequestHandler(t)
	db := &savingDB{}
	rh.store.db = db
	c := rh.subManager.devicesSubscription
	c.reconnectInterval = time.Hour
	c.tracerProvider = noop.NewTracerProvider()
	c.provider = &testOriginProvider{}
	victim, _, _ := addTestDevices(t, rh)
	account, ok := rh.store.LoadLinkedAccount("cloud", "victimAccount")
	require.True(t, ok)
	// the target token is not needed, so it is not refreshed (the test cloud has no token endpoint)
	account.Data = account.Data.SetOrigin(expire(account.Data.Origin())).SetTarget(expire(account.Data.Target()))
	require.NoError(t, rh.store.UpdateLinkedAccount(context.Background(), account))
	db.saved.Store(nil)
	db.attempts.Store(0)

	// the refreshed token is used from the memory when the database fails
	db.err = errors.New("not available")
	for range 3 {
		loaded, err := c.loadValidLinkedAccount(context.Background(), victim.d, false)
		require.NoError(t, err)
		require.Equal(t, "new-origin", loaded.Data.Origin().AccessToken.String())
	}
	require.Nil(t, db.saved.Load())
	// the commands do not wait for the database until the backoff expires
	require.Equal(t, int32(1), db.attempts.Load())
	data, unlock, err := rh.store.lockLinkedAccountTokens(context.Background(), "cloud", "victimAccount")
	require.NoError(t, err)
	require.True(t, data.refreshFailedAt.IsZero())
	unlock()

	// and it is stored by a later command although it is still valid
	db.err = nil
	c.reconnectInterval = 0
	loaded, err := c.loadValidLinkedAccount(context.Background(), victim.d, false)
	require.NoError(t, err)
	require.Equal(t, "new-origin", loaded.Data.Origin().AccessToken.String())
	saved := db.saved.Load()
	require.NotNil(t, saved)
	require.Equal(t, "new-origin", saved.Data.Origin().AccessToken.String())
	require.False(t, rh.store.needStoreTokens("cloud", "victimAccount", 0))
}
