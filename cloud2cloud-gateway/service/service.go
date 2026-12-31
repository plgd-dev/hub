package service

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sync"

	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store/mongodb"
	pbGRPC "github.com/plgd-dev/hub/v2/grpc-gateway/pb"
	"github.com/plgd-dev/hub/v2/pkg/fn"
	"github.com/plgd-dev/hub/v2/pkg/fsnotify"
	"github.com/plgd-dev/hub/v2/pkg/log"
	kitNetGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	grpcClient "github.com/plgd-dev/hub/v2/pkg/net/grpc/client"
	pkgHttp "github.com/plgd-dev/hub/v2/pkg/net/http"
	pkgHttpJwt "github.com/plgd-dev/hub/v2/pkg/net/http/jwt"
	"github.com/plgd-dev/hub/v2/pkg/net/listener"
	otelClient "github.com/plgd-dev/hub/v2/pkg/opentelemetry/collector/client"
	cmClient "github.com/plgd-dev/hub/v2/pkg/security/certManager/client"
	"github.com/plgd-dev/hub/v2/pkg/security/jwt/validator"
	"github.com/plgd-dev/hub/v2/pkg/sync/task/queue"
	raClient "github.com/plgd-dev/hub/v2/resource-aggregate/client"
	natsClient "github.com/plgd-dev/hub/v2/resource-aggregate/cqrs/eventbus/nats/client"
	"github.com/plgd-dev/hub/v2/resource-aggregate/cqrs/eventbus/nats/subscriber"
	"github.com/plgd-dev/hub/v2/resource-aggregate/cqrs/utils"
	"go.opentelemetry.io/otel/trace"
)

const serviceName = "cloud2cloud-gateway"

// Server handle HTTP request
type Server struct {
	server           *http.Server
	listener         *listener.Server
	cancelSubMgrFunc context.CancelFunc
	subMgrDoneWg     *sync.WaitGroup
}

// Path patterns of the authorization rules. They are matched against the path of the request only (see
// newAuthInterceptor), so the query cannot change which rule applies.
const (
	authUUIDPattern    = `[0-9a-fA-F]{8}\-[0-9a-fA-F]{4}\-[0-9a-fA-F]{4}\-[0-9a-fA-F]{4}\-[0-9a-fA-F]{12}`
	authDevicesPattern = `^[\/]+api[\/]+v1[\/]+devices`
	authDevicePattern  = authDevicesPattern + `[\/]+` + authUUIDPattern
)

var (
	readScope  = []*regexp.Regexp{regexp.MustCompile(`r:.*`)}
	writeScope = []*regexp.Regexp{regexp.MustCompile(`w:.*`)}
)

func authRule(pattern string, scopes []*regexp.Regexp) pkgHttpJwt.AuthArgs {
	return pkgHttpJwt.AuthArgs{
		URI:    regexp.MustCompile(pattern),
		Scopes: scopes,
	}
}

// https://openconnectivity.org/draftspecs/Gaborone/OCF_Cloud_API_for_Cloud_Services.pdf
//
// The first matching rule of the method is applied, so the order matters.
var authRules = map[string][]pkgHttpJwt.AuthArgs{
	http.MethodGet: {
		// retrieve all devices
		authRule(authDevicesPattern+`[\/]*$`, readScope),
		// retrieve devices subscription
		authRule(authDevicesPattern+`[\/]+subscriptions[\/]+`+authUUIDPattern+`[\/]*$`, readScope),
		// retrieve device
		authRule(authDevicePattern+`[\/]*$`, readScope),
		// retrieve resource, device subscription and resource subscription
		authRule(authDevicePattern+`[\/]+.*$`, readScope),
	},
	http.MethodPost: {
		// subscribe to devices
		authRule(authDevicesPattern+`[\/]+subscriptions[\/]*$`, readScope),
		// subscribe to device
		authRule(authDevicePattern+`[\/]+subscriptions[\/]*$`, readScope),
		// subscribe to resource
		authRule(authDevicePattern+`[\/]+.*[\/]+subscriptions[\/]*$`, readScope),
		// update resource
		authRule(authDevicePattern+`[\/]+.*$`, writeScope),
	},
	http.MethodDelete: {
		// cancel devices subscription
		authRule(authDevicesPattern+`[\/]+subscriptions[\/]+`+authUUIDPattern+`[\/]*$`, readScope),
		// cancel device subscription
		authRule(authDevicePattern+`[\/]+subscriptions[\/]+`+authUUIDPattern+`[\/]*$`, readScope),
		// cancel resource subscription
		authRule(authDevicePattern+`[\/]+.*[\/]+subscriptions[\/]+`+authUUIDPattern+`[\/]*$`, readScope),
	},
}

// newAuthInterceptor creates the interceptor that validates the token and the scopes of a request. The rules are
// matched against the path of the request URI, without the query, the same way the router resolves the handler.
func newAuthInterceptor(validator pkgHttpJwt.Validator) pkgHttpJwt.Interceptor {
	interceptor := pkgHttpJwt.NewInterceptorWithValidator(validator, authRules)
	return func(ctx context.Context, method, requestURI string) (context.Context, error) {
		return interceptor(ctx, method, requestPath(requestURI))
	}
}

func newGrpcGatewayClient(config GrpcGatewayConfig, fileWatcher *fsnotify.Watcher, logger log.Logger, tracerProvider trace.TracerProvider) (pbGRPC.GrpcGatewayClient, func(), error) {
	var fl fn.FuncList
	conn, err := grpcClient.New(config.Connection, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot connect to grpc-gateway: %w", err)
	}
	fl.AddFunc(func() {
		if err := conn.Close(); err != nil && !kitNetGrpc.IsContextCanceled(err) {
			logger.Errorf("error occurs during closing of the connection to grpc-gateway: %w", err)
		}
	})
	client := pbGRPC.NewGrpcGatewayClient(conn.GRPC())
	return client, fl.ToFunction(), nil
}

func newResourceSubscriber(config Config, fileWatcher *fsnotify.Watcher, logger log.Logger, tracerProvider trace.TracerProvider) (*subscriber.Subscriber, func(), error) {
	var fl fn.FuncList
	nats, err := natsClient.New(config.Clients.Eventbus.NATS.Config, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot create nats client: %w", err)
	}
	fl.AddFunc(nats.Close)

	pool, err := queue.New(config.TaskQueue)
	if err != nil {
		fl.Execute()
		return nil, nil, fmt.Errorf("cannot create job queue %w", err)
	}
	fl.AddFunc(pool.Release)

	resourceSubscriber, err := subscriber.New(nats.GetConn(),
		config.Clients.Eventbus.NATS.PendingLimits, config.Clients.Eventbus.NATS.LeadResourceType.IsEnabled(),
		logger,
		subscriber.WithGoPool(func(f func()) error { return pool.Submit(f) }),
		subscriber.WithUnmarshaler(utils.Unmarshal))
	if err != nil {
		fl.Execute()
		return nil, nil, fmt.Errorf("cannot create eventbus subscriber: %w", err)
	}
	fl.AddFunc(resourceSubscriber.Close)

	return resourceSubscriber, fl.ToFunction(), nil
}

func newResourceAggregateClient(config ResourceAggregateConfig, subscriber *subscriber.Subscriber, fileWatcher *fsnotify.Watcher, logger log.Logger, tracerProvider trace.TracerProvider) (*raClient.Client, func(), error) {
	var fl fn.FuncList
	conn, err := grpcClient.New(config.Connection, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot connect to resource aggregate: %w", err)
	}
	fl.AddFunc(func() {
		if err := conn.Close(); err != nil && !kitNetGrpc.IsContextCanceled(err) {
			logger.Errorf("error occurs during closing of the connection to resource-aggregate: %w", err)
		}
	})
	client := raClient.New(conn.GRPC(), subscriber)
	return client, fl.ToFunction(), nil
}

func newSubscriptionManager(ctx context.Context, cfg Config, gwClient pbGRPC.GrpcGatewayClient, emitEvent emitEventFunc, fileWatcher *fsnotify.Watcher, logger log.Logger, tracerProvider trace.TracerProvider) (*SubscriptionManager, func(), error) {
	var fl fn.FuncList
	certManager, err := cmClient.New(cfg.Clients.Storage.MongoDB.TLS, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot create cert manager: %w", err)
	}
	fl.AddFunc(certManager.Close)

	store, err := mongodb.NewStore(ctx, cfg.Clients.Storage.MongoDB, certManager.GetTLSConfig(), tracerProvider)
	if err != nil {
		fl.Execute()
		return nil, nil, fmt.Errorf("cannot create mongodb subscription store: %w", err)
	}
	fl.AddFunc(func() {
		if err := store.Close(ctx); err != nil {
			log.Errorf("failed to close subscription store: %w", err)
		}
	})

	subMgr := NewSubscriptionManager(ctx, store, gwClient, cfg.Clients.Subscription.HTTP.ReconnectInterval, emitEvent, ownerClaimOrDefault(cfg.APIs.HTTP.Authorization.OwnerClaim))
	if err := subMgr.LoadSubscriptions(); err != nil {
		fl.Execute()
		return nil, nil, fmt.Errorf("cannot load subscriptions: %w", err)
	}

	return subMgr, fl.ToFunction(), nil
}

// New parses configuration and creates new Server with provided store and bus
func New(ctx context.Context, config Config, fileWatcher *fsnotify.Watcher, logger log.Logger) (*Server, error) {
	otelClient, err := otelClient.New(ctx, config.Clients.OpenTelemetryCollector.Config, serviceName, fileWatcher, logger)
	if err != nil {
		return nil, fmt.Errorf("cannot create open telemetry collector client: %w", err)
	}
	tracerProvider := otelClient.GetTracerProvider()

	listener, err := listener.New(config.APIs.HTTP.Connection, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, fmt.Errorf("cannot create http listener: %w", err)
	}
	closeListener := func() {
		if errC := listener.Close(); errC != nil {
			logger.Errorf("cannot close http listener: %v", errC)
		}
	}

	validator, err := validator.New(ctx, config.APIs.HTTP.Authorization.Config, fileWatcher, logger, tracerProvider)
	if err != nil {
		closeListener()
		return nil, fmt.Errorf("cannot create validator: %w", err)
	}
	listener.AddCloseFunc(validator.Close)
	auth := newAuthInterceptor(validator)

	gwClient, closeGwClient, err := newGrpcGatewayClient(config.Clients.GrpcGateway, fileWatcher, logger, tracerProvider)
	if err != nil {
		closeListener()
		return nil, fmt.Errorf("cannot create grpc client: %w", err)
	}
	listener.AddCloseFunc(closeGwClient)

	subscriber, closeSubscriberFn, err := newResourceSubscriber(config, fileWatcher, logger, tracerProvider)
	if err != nil {
		closeListener()
		return nil, fmt.Errorf("cannot create resource subscriber: %w", err)
	}
	listener.AddCloseFunc(closeSubscriberFn)

	raClient, closeRaClient, err := newResourceAggregateClient(config.Clients.ResourceAggregate, subscriber, fileWatcher, logger, tracerProvider)
	if err != nil {
		closeListener()
		return nil, fmt.Errorf("cannot create resource-aggregate client: %w", err)
	}
	listener.AddCloseFunc(closeRaClient)

	destinationPolicy, err := newDestinationPolicy(config.Clients.Subscription.HTTP.Destination)
	if err != nil {
		closeListener()
		return nil, fmt.Errorf("cannot create destination policy: %w", err)
	}

	emitEvent, closeEmitEventFn, err := createEmitEventFunc(config.Clients.Subscription.HTTP.TLS, config.Clients.Subscription.HTTP.EmitEventTimeout, destinationPolicy, fileWatcher, logger, tracerProvider)
	if err != nil {
		closeListener()
		return nil, fmt.Errorf("cannot create emit event function: %w", err)
	}
	listener.AddCloseFunc(closeEmitEventFn)

	ctx, cancelSubMgrFunc := context.WithCancel(context.Background())
	subMgr, closeSubMgrFn, err := newSubscriptionManager(ctx, config, gwClient, emitEvent, fileWatcher, logger, tracerProvider)
	if err != nil {
		cancelSubMgrFunc()
		closeListener()
		return nil, fmt.Errorf("cannot create subscription manager: %w", err)
	}
	listener.AddCloseFunc(closeSubMgrFn)

	var subMgrWg sync.WaitGroup
	subMgrWg.Add(1)
	go func() {
		defer subMgrWg.Done()
		subMgr.Run()
	}()

	requestHandler := NewRequestHandler(gwClient, raClient, subMgr, emitEvent, destinationPolicy, validator, ownerClaimOrDefault(config.APIs.HTTP.Authorization.OwnerClaim))

	httpServer := http.Server{
		Handler:           pkgHttp.OpenTelemetryNewHandler(NewHTTP(requestHandler, auth, logger), serviceName, tracerProvider),
		ReadTimeout:       config.APIs.HTTP.Server.ReadTimeout,
		ReadHeaderTimeout: config.APIs.HTTP.Server.ReadHeaderTimeout,
		WriteTimeout:      config.APIs.HTTP.Server.WriteTimeout,
		IdleTimeout:       config.APIs.HTTP.Server.IdleTimeout,
	}

	server := Server{
		server:           &httpServer,
		listener:         listener,
		cancelSubMgrFunc: cancelSubMgrFunc,
		subMgrDoneWg:     &subMgrWg,
	}

	return &server, nil
}

// Serve starts the service's HTTP server and blocks
func (s *Server) Serve() error {
	defer func() {
		s.subMgrDoneWg.Wait()
	}()
	return s.server.Serve(s.listener)
}

// Shutdown ends serving
func (s *Server) Close() error {
	s.cancelSubMgrFunc()
	return s.server.Shutdown(context.Background())
}
