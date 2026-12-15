package mongodb

import (
	"context"
	"crypto/tls"
	"errors"

	pkgMongo "github.com/plgd-dev/hub/v2/pkg/mongodb"
	"go.opentelemetry.io/otel/trace"
)

type Store struct {
	*pkgMongo.Store
}

func NewStore(ctx context.Context, cfg pkgMongo.Config, tls *tls.Config, tracerProvider trace.TracerProvider) (*Store, error) {
	m, err := pkgMongo.NewStore(ctx, &cfg, tls, tracerProvider)
	if err != nil {
		return nil, err
	}
	s := Store{m}
	s.SetOnClear(s.clearDatabases)
	return &s, nil
}

func (s *Store) clearDatabases(ctx context.Context) error {
	var errs []error
	if err := s.Collection(resLinkedAccountCName).Drop(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := s.Collection(resLinkedCloudCName).Drop(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
