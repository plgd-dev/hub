package mongodb

import (
	"context"
	"errors"
	"fmt"

	"github.com/plgd-dev/hub/v2/certificate-authority/store"
	"github.com/plgd-dev/hub/v2/pkg/fsnotify"
	"github.com/plgd-dev/hub/v2/pkg/log"
	pkgMongo "github.com/plgd-dev/hub/v2/pkg/mongodb"
	"github.com/plgd-dev/hub/v2/pkg/security/certManager/client"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.opentelemetry.io/otel/trace"
)

type Store struct {
	*pkgMongo.Store
	logger log.Logger
}

var deviceIDKeyQueryIndex = mongo.IndexModel{
	Keys: bson.D{
		{Key: store.DeviceIDKey, Value: 1},
		{Key: store.OwnerKey, Value: 1},
	},
}

// ownerKeyQueryIndex serves queries by owner only, e.g. the check whether a UUID is used by another owner.
var ownerKeyQueryIndex = mongo.IndexModel{
	Keys: bson.D{
		{Key: store.OwnerKey, Value: 1},
	},
}

var commonNameKeyQueryIndex = mongo.IndexModel{
	Keys: bson.D{
		{Key: store.CommonNameKey, Value: 1},
		{Key: store.OwnerKey, Value: 1},
	},
}

type MongoIterator[T any] struct {
	Cursor *mongo.Cursor
	err    error
}

func (i *MongoIterator[T]) Next(ctx context.Context, s *T) bool {
	if !i.Cursor.Next(ctx) {
		return false
	}
	if err := i.Cursor.Decode(s); err != nil {
		// the cursor does not keep a decode error, the iteration must not end as if all documents were visited; the ID
		// of the document helps to find it
		i.err = fmt.Errorf("cannot decode document %v: %w", i.Cursor.Current.Lookup("_id"), err)
		return false
	}
	return true
}

func (i *MongoIterator[T]) Err() error {
	if i.err != nil {
		return i.err
	}
	return i.Cursor.Err()
}

func processCursor[T any](ctx context.Context, cr *mongo.Cursor, p store.Process[T]) (int, error) {
	var errs []error
	iter := MongoIterator[T]{
		Cursor: cr,
	}
	count := 0
	for {
		var stored T
		if !iter.Next(ctx, &stored) {
			break
		}
		err := p(&stored)
		if err != nil {
			errs = append(errs, err)
			break
		}
		count++
	}
	errs = append(errs, iter.Err())
	errClose := cr.Close(ctx)
	errs = append(errs, errClose)
	return count, errors.Join(errs...)
}

func New(ctx context.Context, cfg *Config, fileWatcher *fsnotify.Watcher, logger log.Logger, tracerProvider trace.TracerProvider) (*Store, error) {
	certManager, err := client.New(cfg.Mongo.TLS, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, fmt.Errorf("could not create cert manager: %w", err)
	}
	m, err := pkgMongo.NewStoreWithCollections(ctx, &cfg.Mongo, certManager.GetTLSConfig(), tracerProvider, map[string][]mongo.IndexModel{
		signingRecordsCol: {commonNameKeyQueryIndex, deviceIDKeyQueryIndex, ownerKeyQueryIndex},
		revocationListCol: nil,
	})
	if err != nil {
		certManager.Close()
		return nil, err
	}
	s := Store{
		Store:  m,
		logger: logger,
	}
	s.SetOnClear(s.clearDatabases)
	s.AddCloseFunc(certManager.Close)
	return &s, nil
}

func (s *Store) clearDatabases(ctx context.Context) error {
	return errors.Join(
		s.Collection(signingRecordsCol).Drop(ctx),
		s.Collection(revocationListCol).Drop(ctx),
	)
}

func (s *Store) Close(ctx context.Context) error {
	return s.Store.Close(ctx)
}
