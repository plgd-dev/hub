package grpc

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// errOwnershipNotVerified is returned while the signing records stored before the ownership check are not migrated:
// the ownership of a device cannot be verified until then.
var errOwnershipNotVerified = errors.New("the ownership of the device cannot be verified yet, the signing records are being migrated")

// the intervals of the retries of a failed migration (variables for tests)
var (
	legacyRecordsMinRetryInterval = 10 * time.Second
	legacyRecordsMaxRetryInterval = 10 * time.Minute
)

// legacyRecords is the state of the migration of the signing records stored before the ownership check. The
// ownership check needs the device ID of every active device record and the stored spellings of the owner UUIDs (an
// owner stored in another form than the canonical UUID can no longer sign certificates, so the spellings do not
// change after the migration).
type legacyRecords struct {
	migrated atomic.Bool
	// ownerSpellings maps the canonical owner UUID to the stored non-canonical spellings of the owner
	ownerSpellings atomic.Pointer[map[string][]string]

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// ownerSpellingsOf returns the stored non-canonical spellings of the owner UUID.
func (l *legacyRecords) ownerSpellingsOf(ownerUUID string) []string {
	m := l.ownerSpellings.Load()
	if m == nil {
		return nil
	}
	return (*m)[ownerUUID]
}

// migrateLegacyRecords sets the device IDs of the stored records and loads the stored spellings of the owner UUIDs.
// The ownership check fails closed until it succeeds.
func (s *CertificateAuthorityServer) migrateLegacyRecords(ctx context.Context) error {
	n, err := s.store.BackfillDeviceIDs(ctx, DeviceIDFromCommonName)
	if n > 0 {
		s.logger.Infof("device IDs of %v signing records were set", n)
	}
	if err != nil {
		return err
	}
	spellings := make(map[string][]string)
	err = s.store.LoadOwners(ctx, func(owner string) error {
		id, errP := uuid.Parse(owner)
		if errP != nil {
			return nil //nolint:nilerr // the owner is not a UUID
		}
		if canonical := id.String(); canonical != owner {
			spellings[canonical] = append(spellings[canonical], owner)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.legacyRecords.ownerSpellings.Store(&spellings)
	s.legacyRecords.migrated.Store(true)
	return nil
}

// startLegacyRecordsMigration migrates the records. If the migration fails, the service keeps running (e.g. an invalid
// record or a timeout on a large table must not stop it) and the migration is retried in the background.
func (s *CertificateAuthorityServer) startLegacyRecordsMigration() {
	ctx, cancel := context.WithCancel(context.Background())
	s.legacyRecords.cancel = cancel
	err := s.migrateLegacyRecords(ctx)
	if err == nil {
		return
	}
	s.logger.Errorf("cannot migrate the signing records, certificates with the UUID of a device are not signed until the migration succeeds: %v", err)
	s.legacyRecords.wg.Add(1)
	go func() {
		defer s.legacyRecords.wg.Done()
		interval := legacyRecordsMinRetryInterval
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
			errM := s.migrateLegacyRecords(ctx)
			if errM == nil {
				s.logger.Infof("the signing records were migrated")
				return
			}
			s.logger.Errorf("cannot migrate the signing records: %v", errM)
			interval = min(interval*2, legacyRecordsMaxRetryInterval)
		}
	}()
}

func (s *CertificateAuthorityServer) stopLegacyRecordsMigration() {
	if s.legacyRecords.cancel != nil {
		s.legacyRecords.cancel()
	}
	s.legacyRecords.wg.Wait()
}
