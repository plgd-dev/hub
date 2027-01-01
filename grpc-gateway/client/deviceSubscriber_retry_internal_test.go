package client

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	pbGRPC "github.com/plgd-dev/hub/v2/grpc-gateway/pb"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"github.com/plgd-dev/hub/v2/resource-aggregate/cqrs/eventbus"
	"github.com/plgd-dev/hub/v2/resource-aggregate/events"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type retryOperations struct {
	testOperations
	mutex     sync.Mutex
	errs      map[string][]error // errors returned by the first calls for the resource
	processed []string
}

func (o *retryOperations) UpdateResource(_ context.Context, e *events.ResourceUpdatePending) error {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	href := e.GetResourceId().GetHref()
	o.processed = append(o.processed, href)
	if errs := o.errs[href]; len(errs) > 0 {
		o.errs[href] = errs[1:]
		return errs[0]
	}
	return nil
}

func (o *retryOperations) getProcessed() []string {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	return append([]string(nil), o.processed...)
}

type pendingCommandsStream struct {
	grpc.ServerStreamingClient[pbGRPC.PendingCommand]
	commands []*events.ResourceUpdatePending
}

func (s *pendingCommandsStream) Recv() (*pbGRPC.PendingCommand, error) {
	if len(s.commands) == 0 {
		return nil, io.EOF
	}
	c := s.commands[0]
	s.commands = s.commands[1:]
	return &pbGRPC.PendingCommand{Command: &pbGRPC.PendingCommand_ResourceUpdatePending{ResourceUpdatePending: c}}, nil
}

func (s *pendingCommandsStream) RecvMsg(m any) error {
	c, err := s.Recv()
	if err != nil {
		return err
	}
	proto.Merge(m.(proto.Message), c)
	return nil
}

func (s *pendingCommandsStream) CloseSend() error { return nil }

type pendingCommandsClient struct {
	pbGRPC.GrpcGatewayClient
	commands []*events.ResourceUpdatePending
	mutex    sync.Mutex
	errs     []error // errors returned by the first calls
	calls    int
}

func (c *pendingCommandsClient) GetPendingCommands(context.Context, *pbGRPC.GetPendingCommandsRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pbGRPC.PendingCommand], error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.calls++
	if len(c.errs) > 0 {
		err := c.errs[0]
		c.errs = c.errs[1:]
		return nil, err
	}
	return &pendingCommandsStream{commands: c.commands}, nil
}

func (c *pendingCommandsClient) getCalls() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.calls
}

func newUpdatePending(href string, version uint64) *events.ResourceUpdatePending {
	return &events.ResourceUpdatePending{
		ResourceId:    commands.NewResourceID("11111111-1111-4111-8111-111111111111", href),
		EventMetadata: &events.EventMetadata{Version: version},
	}
}

// startTestSubscriber starts a subscriber which is not connected to the event bus.
func startTestSubscriber(t *testing.T, client *pendingCommandsClient, ops Operations, retryInterval time.Duration) *DeviceSubscriber {
	s := &DeviceSubscriber{
		rdClient:       client,
		reconnectChan:  make(chan bool, 1),
		setHandlerChan: make(chan *setHandlerRequest, 1),
		done:           make(chan struct{}),
		factoryRetry: func() RetryFunc {
			return func() (time.Time, error) { return time.Now().Add(retryInterval), nil }
		},
		getContext:     func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
		tracerProvider: noop.NewTracerProvider(),
	}
	var wg sync.WaitGroup
	s.closeFunc = wg.Wait
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.reconnect()
	}()
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	if ops != nil {
		s.SubscribeToPendingCommands(context.Background(), NewDeviceSubscriptionHandlers(ops))
	}
	return s
}

func TestDeviceSubscriberRetriesFailedCommand(t *testing.T) {
	ops := &retryOperations{errs: map[string][]error{
		"/b": {
			fmt.Errorf("%w: test", ErrRetryCommand),
			fmt.Errorf("%w: %w", ErrRetryCommand, status.Error(codes.Unavailable, "test")),
		},
	}}
	client := &pendingCommandsClient{commands: []*events.ResourceUpdatePending{
		newUpdatePending("/a", 0), newUpdatePending("/b", 0), newUpdatePending("/b", 5), newUpdatePending("/c", 1),
	}}
	startTestSubscriber(t, client, ops, time.Millisecond)
	// only the failed command is processed again and the order is kept
	want := []string{"/a", "/b", "/b", "/b", "/b", "/c"}
	require.Eventually(t, func() bool { return len(ops.getProcessed()) >= len(want) }, 5*time.Second, time.Millisecond)
	require.Equal(t, want, ops.getProcessed())
	require.Equal(t, 3, client.getCalls())
}

func TestDeviceSubscriberSkipsCommandFailedPermanently(t *testing.T) {
	ops := &retryOperations{errs: map[string][]error{"/a": {status.Error(codes.InvalidArgument, "test")}}}
	client := &pendingCommandsClient{commands: []*events.ResourceUpdatePending{newUpdatePending("/a", 1), newUpdatePending("/b", 1)}}
	startTestSubscriber(t, client, ops, time.Millisecond)
	require.Eventually(t, func() bool { return len(ops.getProcessed()) >= 2 }, 5*time.Second, time.Millisecond)
	require.Equal(t, []string{"/a", "/b"}, ops.getProcessed())
}

func TestDeviceSubscriberReconnectDuringRetry(t *testing.T) {
	ops := &retryOperations{}
	client := &pendingCommandsClient{
		commands: []*events.ResourceUpdatePending{newUpdatePending("/a", 1)},
		errs:     []error{status.Error(codes.Unavailable, "test")},
	}
	s := startTestSubscriber(t, client, ops, time.Hour)
	require.Eventually(t, func() bool { return client.getCalls() == 1 }, 5*time.Second, time.Millisecond)
	s.triggerReconnect()
	require.Eventually(t, func() bool { return len(ops.getProcessed()) == 1 }, 5*time.Second, time.Millisecond)
}

func TestDeviceSubscriberReconnectBeforeHandlerIsSet(t *testing.T) {
	ops := &retryOperations{}
	client := &pendingCommandsClient{commands: []*events.ResourceUpdatePending{newUpdatePending("/a", 1)}}
	s := startTestSubscriber(t, client, nil, time.Hour)
	s.triggerReconnect()
	require.Eventually(t, func() bool { return len(s.reconnectChan) == 0 }, 5*time.Second, time.Millisecond)
	s.SubscribeToPendingCommands(context.Background(), NewDeviceSubscriptionHandlers(ops))
	require.Eventually(t, func() bool { return len(ops.getProcessed()) == 1 }, 5*time.Second, time.Millisecond)
}

type testEvent struct {
	eventbus.EventUnmarshaler
	event *events.ResourceUpdatePending
}

func (e testEvent) EventType() string { return e.event.EventType() }
func (e testEvent) Unmarshal(v interface{}) error {
	proto.Merge(v.(proto.Message), e.event)
	return nil
}

type testIter struct{ events []testEvent }

func (i *testIter) Next(context.Context) (eventbus.EventUnmarshaler, bool) {
	if len(i.events) == 0 {
		return nil, false
	}
	e := i.events[0]
	i.events = i.events[1:]
	return e, true
}
func (i *testIter) Err() error { return nil }

func TestDeviceSubscriberRetriesCommandFromEventBus(t *testing.T) {
	ops := &retryOperations{}
	client := &pendingCommandsClient{commands: []*events.ResourceUpdatePending{newUpdatePending("/a", 1)}}
	s := startTestSubscriber(t, client, ops, time.Hour)
	require.Eventually(t, func() bool { return len(ops.getProcessed()) == 1 }, 5*time.Second, time.Millisecond)

	update := newUpdatePending("/a", 2)
	client.mutex.Lock()
	client.commands = []*events.ResourceUpdatePending{update}
	client.mutex.Unlock()
	ops.mutex.Lock()
	ops.errs = map[string][]error{"/a": {fmt.Errorf("%w: test", ErrRetryCommand)}}
	ops.mutex.Unlock()
	require.ErrorIs(t, s.Handle(context.Background(), &testIter{events: []testEvent{{event: update}}}), ErrRetryCommand)
	require.Eventually(t, func() bool { return len(ops.getProcessed()) == 3 }, 5*time.Second, time.Millisecond)

	// an older command is not processed after a newer one
	h := s.getPendingCommandsHandler()
	require.NoError(t, h.HandleResourceUpdatePending(context.Background(), newUpdatePending("/a", 4), false))
	h.forgetEvent(toCRC64(update.GetResourceId().ToUUID().String()+update.EventType()), 3)
	require.NoError(t, h.HandleResourceUpdatePending(context.Background(), newUpdatePending("/a", 3), true))
	require.Len(t, ops.getProcessed(), 4)
}
