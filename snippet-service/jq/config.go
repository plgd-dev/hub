package jq

import (
	"fmt"
	"time"
)

const (
	// DefaultTimeout is the default maximal time to evaluate one jq expression.
	DefaultTimeout = 100 * time.Millisecond
	// DefaultEventTimeout is the default maximal total time to evaluate all jq expressions for one event.
	DefaultEventTimeout = time.Second
)

// Config limits the evaluation of jq expressions. Zero values are replaced by defaults.
type Config struct {
	// Timeout is the maximal time to evaluate one jq expression.
	Timeout time.Duration `yaml:"timeout" json:"timeout"`
	// EventTimeout is the maximal total time to evaluate all jq expressions for one event.
	EventTimeout time.Duration `yaml:"eventTimeout" json:"eventTimeout"`
}

func (c *Config) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("timeout('%v') - must not be negative", c.Timeout)
	}
	if c.EventTimeout < 0 {
		return fmt.Errorf("eventTimeout('%v') - must not be negative", c.EventTimeout)
	}
	return nil
}

// GetTimeout returns the configured timeout or DefaultTimeout.
func (c Config) GetTimeout() time.Duration {
	if c.Timeout <= 0 {
		return DefaultTimeout
	}
	return c.Timeout
}

// GetEventTimeout returns the configured event timeout or DefaultEventTimeout.
func (c Config) GetEventTimeout() time.Duration {
	if c.EventTimeout <= 0 {
		return DefaultEventTimeout
	}
	return c.EventTimeout
}
