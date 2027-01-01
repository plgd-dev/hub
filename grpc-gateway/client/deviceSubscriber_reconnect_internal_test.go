package client

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	pbGRPC "github.com/plgd-dev/hub/v2/grpc-gateway/pb"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"github.com/plgd-dev/hub/v2/resource-aggregate/events"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type reconnectOperations struct {
	testOperations
	mutex     sync.Mutex
	processed []string
}

func (o *reconnectOperations) UpdateResource(_ context.Context, e *events.ResourceUpdatePending) error {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	o.processed = append(o.processed, e.GetResourceId().GetHref())
	return nil
}

func (o *reconnectOperations) getProcessed() []string {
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

func (c *pendingCommandsClient) GetPendingCommands(_ context.Context, _ *pbGRPC.GetPendingCommandsRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pbGRPC.PendingCommand], error) {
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

func TestDeviceSubscriberReconnectDuringRetry(t *testing.T) {
	ops := &reconnectOperations{}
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
	ops := &reconnectOperations{}
	client := &pendingCommandsClient{commands: []*events.ResourceUpdatePending{newUpdatePending("/a", 1)}}
	s := startTestSubscriber(t, client, nil, time.Hour)
	s.triggerReconnect()
	require.Eventually(t, func() bool { return len(s.reconnectChan) == 0 }, 5*time.Second, time.Millisecond)
	s.SubscribeToPendingCommands(context.Background(), NewDeviceSubscriptionHandlers(ops))
	require.Eventually(t, func() bool { return len(ops.getProcessed()) == 1 }, 5*time.Second, time.Millisecond)
}
