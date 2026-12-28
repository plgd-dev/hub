package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrInvalidRecord is reported by SubscriptionIter.Err when records that cannot be decoded were skipped.
var ErrInvalidRecord = errors.New("invalid record")

// InvalidRecordError is the error of a record that cannot be decoded, it is ErrInvalidRecord.
type InvalidRecordError struct {
	ID  any
	Err error
}

func (e *InvalidRecordError) Error() string {
	return fmt.Sprintf("%v %v: %v", ErrInvalidRecord, e.ID, e.Err)
}

func (e *InvalidRecordError) Is(target error) bool {
	return target == ErrInvalidRecord
}

func (e *InvalidRecordError) Unwrap() error {
	return e.Err
}

type SubscriptionQuery struct {
	SubscriptionID string
	DeviceID       string
	Href           string
	Type           Type
}

type DevicesSubscriptionQuery struct {
	SubscriptionID string
	LastCheck      time.Time
}

type SubscriptionIter interface {
	Next(ctx context.Context, sub *Subscription) bool
	Err() error
}

type SubscriptionHandler interface {
	Handle(ctx context.Context, iter SubscriptionIter) (err error)
}

type Store interface {
	SaveSubscription(ctx context.Context, sub Subscription) error
	PopSubscription(ctx context.Context, subscriptionID string) (Subscription, error)
	LoadSubscriptions(ctx context.Context, query SubscriptionQuery, h SubscriptionHandler) error
	IncrementSubscriptionSequenceNumber(ctx context.Context, subscriptionID string) (uint64, error)
	SetInitialized(ctx context.Context, subscriptionID string) error
}
