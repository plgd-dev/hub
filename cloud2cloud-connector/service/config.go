package service

import (
	"fmt"
	"time"

	"github.com/plgd-dev/hub/v2/pkg/config"
	"github.com/plgd-dev/hub/v2/pkg/log"
	"github.com/plgd-dev/hub/v2/pkg/mongodb"
	grpcClient "github.com/plgd-dev/hub/v2/pkg/net/grpc/client"
	"github.com/plgd-dev/hub/v2/pkg/net/http"
	"github.com/plgd-dev/hub/v2/pkg/net/http/server"
	"github.com/plgd-dev/hub/v2/pkg/net/listener"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	natsClient "github.com/plgd-dev/hub/v2/resource-aggregate/cqrs/eventbus/nats/client"
)

// Config represents application configuration
type Config struct {
	Log           log.Config          `yaml:"log" json:"log"`
	APIs          APIsConfig          `yaml:"apis" json:"apis"`
	Clients       ClientsConfig       `yaml:"clients" json:"clients"`
	TaskProcessor TaskProcessorConfig `yaml:"taskProcessor" json:"taskProcessor"`
}

func (c *Config) Validate() error {
	if err := c.Log.Validate(); err != nil {
		return fmt.Errorf("log.%w", err)
	}
	if err := c.APIs.Validate(); err != nil {
		return fmt.Errorf("apis.%w", err)
	}
	if err := c.Clients.Validate(); err != nil {
		return fmt.Errorf("clients.%w", err)
	}
	if err := c.TaskProcessor.Validate(); err != nil {
		return fmt.Errorf("taskProcessor.%w", err)
	}
	return nil
}

type APIsConfig struct {
	HTTP HTTPConfig `yaml:"http" json:"http"`
}

func (c *APIsConfig) Validate() error {
	if err := c.HTTP.Validate(); err != nil {
		return fmt.Errorf("http.%w", err)
	}
	return nil
}

// DefaultMaxRequestBodySize is used when maxRequestBodySize is not set.
const DefaultMaxRequestBodySize = 4 * 1024 * 1024

// DefaultMaxEventAge is used when maxEventAge is not set.
const DefaultMaxEventAge = 5 * time.Minute

type HTTPConfig struct {
	EventsURL string `yaml:"eventsURL" json:"eventsUrl"`
	// MaxRequestBodySize is the maximal size of a request body in bytes. Zero means DefaultMaxRequestBodySize.
	MaxRequestBodySize int64 `yaml:"maxRequestBodySize" json:"maxRequestBodySize"`
	// MaxEventAge is the maximal difference between the Event-Timestamp of an event from a linked cloud and the
	// current time, so a recorded event cannot be sent again later. Zero means DefaultMaxEventAge.
	MaxEventAge   time.Duration       `yaml:"maxEventAge" json:"maxEventAge"`
	PullDevices   PullDevicesConfig   `yaml:"pullDevices" json:"pullDevices"`
	Connection    listener.Config     `yaml:",inline" json:",inline"`
	Authorization AuthorizationConfig `yaml:"authorization" json:"authorization"`
	Server        server.Config       `yaml:",inline" json:",inline"`
}

type PullDevicesConfig struct {
	Disabled bool          `yaml:"disabled" json:"disabled"`
	Interval time.Duration `yaml:"interval" json:"interval"`
}

func (c *PullDevicesConfig) Validate() error {
	if c.Interval <= 0 {
		return fmt.Errorf("interval('%v')", c.Interval)
	}
	return nil
}

type AuthorizationConfig struct {
	OwnerClaim string `yaml:"ownerClaim" json:"ownerClaim"`
	// Administrators are the owners (values of the owner claim) allowed to add and delete any linked cloud
	// and to see and delete the linked accounts of all users.
	Administrators []string `yaml:"administrators" json:"administrators"`
	oauth2.Config  `yaml:",inline" json:",inline"`
}

func (c *AuthorizationConfig) Validate() error {
	if c.OwnerClaim == "" {
		return fmt.Errorf("ownerClaim('%v')", c.OwnerClaim)
	}
	return c.Config.Validate()
}

func (c *HTTPConfig) GetMaxRequestBodySize() int64 {
	if c.MaxRequestBodySize <= 0 {
		return DefaultMaxRequestBodySize
	}
	return c.MaxRequestBodySize
}

func (c *HTTPConfig) GetMaxEventAge() time.Duration {
	if c.MaxEventAge <= 0 {
		return DefaultMaxEventAge
	}
	return c.MaxEventAge
}

func (c *HTTPConfig) Validate() error {
	if c.EventsURL == "" {
		return fmt.Errorf("eventsURL('%v')", c.EventsURL)
	}
	if c.MaxRequestBodySize < 0 {
		return fmt.Errorf("maxRequestBodySize('%v')", c.MaxRequestBodySize)
	}
	if c.MaxEventAge < 0 {
		return fmt.Errorf("maxEventAge('%v')", c.MaxEventAge)
	}
	if err := c.PullDevices.Validate(); err != nil {
		return fmt.Errorf("pullDevices('%w')", err)
	}
	if err := c.Connection.Validate(); err != nil {
		return err
	}
	if err := c.Authorization.Validate(); err != nil {
		return fmt.Errorf("authorization.%w'", err)
	}
	return nil
}

type ClientsConfig struct {
	IdentityStore          IdentityStoreConfig               `yaml:"identityStore" json:"identityStore"`
	Eventbus               EventBusConfig                    `yaml:"eventBus" json:"eventBus"`
	GrpcGateway            GrpcGatewayConfig                 `yaml:"grpcGateway" json:"grpcGateway"`
	ResourceAggregate      ResourceAggregateConfig           `yaml:"resourceAggregate" json:"resourceAggregate"`
	Storage                StorageConfig                     `yaml:"storage" json:"storage"`
	Subscription           SubscriptionConfig                `yaml:"subscription" json:"subscription"`
	OpenTelemetryCollector http.OpenTelemetryCollectorConfig `yaml:"openTelemetryCollector" json:"openTelemetryCollector"`
}

func (c *ClientsConfig) Validate() error {
	if err := c.IdentityStore.Validate(); err != nil {
		return fmt.Errorf("identityStore.%w", err)
	}
	if err := c.Eventbus.Validate(); err != nil {
		return fmt.Errorf("eventBus.%w", err)
	}
	if err := c.GrpcGateway.Validate(); err != nil {
		return fmt.Errorf("resourceDirectory.%w", err)
	}
	if err := c.ResourceAggregate.Validate(); err != nil {
		return fmt.Errorf("resourceAggregate.%w", err)
	}
	if err := c.Storage.Validate(); err != nil {
		return fmt.Errorf("storage.%w", err)
	}
	if err := c.Subscription.Validate(); err != nil {
		return fmt.Errorf("subscription.%w", err)
	}
	if err := c.OpenTelemetryCollector.Validate(); err != nil {
		return fmt.Errorf("openTelemetryCollector.%w", err)
	}
	return nil
}

type IdentityStoreConfig struct {
	Connection grpcClient.Config `yaml:"grpc" json:"grpc"`
}

func (c *IdentityStoreConfig) Validate() error {
	if err := c.Connection.Validate(); err != nil {
		return fmt.Errorf("grpc.%w", err)
	}
	return nil
}

type EventBusConfig struct {
	NATS natsClient.ConfigSubscriber `yaml:"nats" json:"nats"`
}

func (c *EventBusConfig) Validate() error {
	if err := c.NATS.Validate(); err != nil {
		return fmt.Errorf("nats.%w", err)
	}
	return nil
}

type GrpcGatewayConfig struct {
	Connection grpcClient.Config `yaml:"grpc" json:"grpc"`
}

func (c *GrpcGatewayConfig) Validate() error {
	if err := c.Connection.Validate(); err != nil {
		return fmt.Errorf("grpc.%w", err)
	}
	return nil
}

type ResourceAggregateConfig struct {
	Connection grpcClient.Config `yaml:"grpc" json:"grpc"`
}

func (c *ResourceAggregateConfig) Validate() error {
	if err := c.Connection.Validate(); err != nil {
		return fmt.Errorf("grpc.%w", err)
	}
	return nil
}

type StorageConfig struct {
	MongoDB mongodb.Config `yaml:"mongoDB" json:"mongoDb"`
}

func (c *StorageConfig) Validate() error {
	if err := c.MongoDB.Validate(); err != nil {
		return fmt.Errorf("mongoDB.%w", err)
	}
	return nil
}

type SubscriptionConfig struct {
	HTTP HTTPSubscriptionConfig `yaml:"http" json:"http"`
}

func (c *SubscriptionConfig) Validate() error {
	if err := c.HTTP.Validate(); err != nil {
		return fmt.Errorf("http.%w", err)
	}
	return nil
}

type HTTPSubscriptionConfig struct {
	ReconnectInterval   time.Duration `yaml:"reconnectInterval" json:"reconnectInterval"`
	ResubscribeInterval time.Duration `yaml:"resubscribeInterval" json:"resubscribeInterval"`
}

func (c *HTTPSubscriptionConfig) Validate() error {
	if c.ReconnectInterval <= 0 {
		return fmt.Errorf("reconnectInterval('%v')", c.ReconnectInterval)
	}
	if c.ResubscribeInterval <= 0 {
		return fmt.Errorf("resubscribeInterval('%v')", c.ResubscribeInterval)
	}
	return nil
}

type TaskProcessorConfig struct {
	CacheSize   int           `yaml:"cacheSize" json:"cacheSize"`
	Timeout     time.Duration `yaml:"timeout" json:"timeout"`
	MaxParallel int           `yaml:"maxParallel" json:"maxParallel"`
	Delay       time.Duration `yaml:"delay" json:"delay"` // Used for CTT test with 10s.
}

func (c *TaskProcessorConfig) Validate() error {
	if c.CacheSize <= 0 {
		return fmt.Errorf("cacheSize('%v')", c.CacheSize)
	}
	if c.Timeout <= 0 {
		return fmt.Errorf("timeout('%v')", c.Timeout)
	}
	if c.MaxParallel <= 0 {
		return fmt.Errorf("maxParallel('%v')", c.MaxParallel)
	}
	return nil
}

// Return string representation of Config
func (c Config) String() string {
	return config.ToString(c)
}
