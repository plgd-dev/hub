package mongodb

import (
	"context"
	"errors"
	"fmt"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	pkgMongo "github.com/plgd-dev/hub/v2/pkg/mongodb"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	subscriptionsCName = "subscriptions"
	typeKey            = "type"
	hrefKey            = "href"
	sequenceNumberKey  = "sequencenumber"
	deviceIDKey        = "deviceid"
	initializedKey     = "initialized"
)

var typeQueryIndex = mongo.IndexModel{
	Keys: bson.D{
		{Key: typeKey, Value: 1},
	},
}

var typeDeviceIDQueryIndex = mongo.IndexModel{
	Keys: bson.D{
		{Key: typeKey, Value: 1},
		{Key: deviceIDKey, Value: 1},
	},
}

var typeResourceIDQueryIndex = mongo.IndexModel{
	Keys: bson.D{
		{Key: typeKey, Value: 1},
		{Key: deviceIDKey, Value: 1},
		{Key: hrefKey, Value: 1},
	},
}

var typeInitializedIDQueryIndex = mongo.IndexModel{
	Keys: bson.D{
		{Key: pkgMongo.IDKey, Value: 1},
		{Key: initializedKey, Value: 1},
	},
}

type DBSub struct {
	ID             string `bson:"_id"`
	URL            string
	CorrelationID  string // uuid
	Type           store.Type
	Accept         []string
	EventTypes     events.EventTypes
	DeviceID       string `bson:"deviceid"`
	Href           string `bson:"href"`
	SequenceNumber uint64 `bson:"sequencenumber"`
	SigningSecret  string
	Initialized    bool `bson:"initialized"`
	AccessToken    string
	Owner          string `bson:"owner,omitempty"`
}

func makeDBSub(sub store.Subscription) DBSub {
	return DBSub{
		ID:             sub.ID,
		URL:            sub.URL,
		CorrelationID:  sub.CorrelationID,
		Type:           sub.Type,
		Accept:         sub.Accept,
		EventTypes:     sub.EventTypes,
		DeviceID:       sub.DeviceID,
		Href:           sub.Href,
		SequenceNumber: sub.SequenceNumber,
		SigningSecret:  sub.SigningSecret,
		Initialized:    sub.Initialized,
		AccessToken:    sub.AccessToken,
		Owner:          sub.Owner,
	}
}

func validateDevicesSubscription(sub store.Subscription) error {
	if sub.DeviceID != "" {
		return errors.New("invalid DeviceID for devices subscription type")
	}
	if sub.Href != "" {
		return errors.New("invalid Href for devices subscription type")
	}
	return nil
}

func validateDeviceSubscription(sub store.Subscription) error {
	if sub.DeviceID == "" {
		return errors.New("invalid DeviceID for device subscription type")
	}
	if sub.Href != "" {
		return errors.New("invalid Href for device subscription type")
	}
	return nil
}

func validateResourceSubscription(sub store.Subscription) error {
	if sub.DeviceID == "" {
		return errors.New("invalid DeviceID for resource subscription type")
	}
	if sub.Href == "" {
		return errors.New("invalid Href for resource subscription type")
	}
	return nil
}

func validateSubscription(sub store.Subscription) error {
	if sub.ID == "" {
		return errors.New("invalid ID")
	}
	if len(sub.EventTypes) == 0 {
		return errors.New("invalid EventTypes")
	}
	if sub.URL == "" {
		return errors.New("invalid URL")
	}
	if sub.SigningSecret == "" {
		return errors.New("invalid SigningSecret")
	}
	if sub.AccessToken == "" {
		return errors.New("invalid AccessToken")
	}

	switch sub.Type {
	case store.Type_Devices:
		return validateDevicesSubscription(sub)
	case store.Type_Device:
		return validateDeviceSubscription(sub)
	case store.Type_Resource:
		return validateResourceSubscription(sub)
	default:
		return fmt.Errorf("not supported Type %v", sub.Type)
	}
}

func (s *Store) SaveSubscription(ctx context.Context, sub store.Subscription) error {
	if err := validateSubscription(sub); err != nil {
		return fmt.Errorf("cannot save resource subscription: %w", err)
	}
	dbsub := makeDBSub(sub)
	col := s.Collection(subscriptionsCName)
	if _, err := col.InsertOne(ctx, dbsub); err != nil {
		return fmt.Errorf("cannot save resource subscription: %w", err)
	}
	return nil
}

func (s *Store) IncrementSubscriptionSequenceNumber(ctx context.Context, subscriptionID string) (uint64, error) {
	col := s.Collection(subscriptionsCName)
	res, err := incrementSubscriptionSequenceNumber(ctx, col, subscriptionID)
	if err != nil {
		return 0, fmt.Errorf("cannot increment sequence number for subscription: %w", err)
	}
	return res, err
}

func (s *Store) SetInitialized(ctx context.Context, subscriptionID string) error {
	col := s.Collection(subscriptionsCName)
	if subscriptionID == "" {
		return errors.New("cannot set initialized: invalid subscriptionId")
	}

	opts := &options.UpdateOptions{}
	opts.SetHint(typeInitializedIDQueryIndex.Keys)
	_, err := col.UpdateOne(ctx, bson.D{{Key: pkgMongo.IDKey, Value: subscriptionID}, {Key: initializedKey, Value: false}}, bson.M{pkgMongo.Set: bson.M{initializedKey: true}}, opts)
	if err != nil {
		return fmt.Errorf("cannot set initialized for %v: %w", subscriptionID, err)
	}
	return nil
}

func (s *Store) PopSubscription(ctx context.Context, subscriptionID string) (sub store.Subscription, err error) {
	var dbsub DBSub
	col := s.Collection(subscriptionsCName)
	res := col.FindOneAndDelete(ctx, bson.M{pkgMongo.IDKey: subscriptionID})
	if res.Err() != nil {
		return sub, res.Err()
	}
	err = res.Decode(&dbsub)
	if err != nil {
		return sub, err
	}
	return convertToSubscription(dbsub), nil
}

func (s *Store) LoadSubscriptions(ctx context.Context, query store.SubscriptionQuery, h store.SubscriptionHandler) error {
	var iter *mongo.Cursor
	var err error

	col := s.Collection(subscriptionsCName)
	switch {
	case query.SubscriptionID != "":
		iter, err = col.Find(ctx, bson.M{pkgMongo.IDKey: query.SubscriptionID})
	case query.Type == "" && query.DeviceID == "" && query.Href == "":
		iter, err = col.Find(ctx, bson.M{})
	case query.Type == "":
		return errors.New("invalid Type")
	case query.DeviceID != "" && query.Href != "":
		q := bson.M{
			typeKey:     query.Type,
			deviceIDKey: query.DeviceID,
			hrefKey:     query.Href,
		}
		iter, err = col.Find(ctx, q, &options.FindOptions{
			Hint: typeResourceIDQueryIndex.Keys,
		})
	case query.DeviceID != "":
		q := bson.M{
			typeKey:     query.Type,
			deviceIDKey: query.DeviceID,
		}
		iter, err = col.Find(ctx, q, &options.FindOptions{
			Hint: typeDeviceIDQueryIndex.Keys,
		})
	default:
		q := bson.M{
			typeKey: query.Type,
		}
		iter, err = col.Find(ctx, q, &options.FindOptions{
			Hint: typeQueryIndex.Keys,
		})
	}
	if errors.Is(err, mongo.ErrNilDocument) {
		return nil
	}
	if err != nil {
		return err
	}

	i := subscriptionIterator{
		iter: iter,
	}
	err = h.Handle(ctx, &i)

	errClose := iter.Close(ctx)
	if err == nil {
		return errClose
	}
	return err
}

type subscriptionIterator struct {
	iter *mongo.Cursor
	err  error
}

func convertToSubscription(sub DBSub) (s store.Subscription) {
	s.ID = sub.ID
	s.URL = sub.URL
	s.CorrelationID = sub.CorrelationID
	s.Type = sub.Type
	s.Accept = sub.Accept
	s.EventTypes = sub.EventTypes
	s.DeviceID = sub.DeviceID
	s.Href = sub.Href
	s.SequenceNumber = sub.SequenceNumber
	s.SigningSecret = sub.SigningSecret
	s.AccessToken = sub.AccessToken
	s.Owner = sub.Owner
	return
}

func (i *subscriptionIterator) Next(ctx context.Context, s *store.Subscription) bool {
	for i.iter.Next(ctx) {
		var sub DBSub
		if err := i.iter.Decode(&sub); err != nil {
			// a record that cannot be decoded does not stop the iteration, Err reports it
			i.err = errors.Join(i.err, fmt.Errorf("%w %v: %w", store.ErrInvalidRecord, i.iter.Current.Lookup(pkgMongo.IDKey), err))
			continue
		}
		*s = convertToSubscription(sub)
		return true
	}
	return false
}

func (i *subscriptionIterator) Err() error {
	return errors.Join(i.iter.Err(), i.err)
}
