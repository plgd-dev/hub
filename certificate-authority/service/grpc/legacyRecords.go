package grpc

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/certificate-authority/store"
)

// errOwnershipNotVerified is returned while the signing records stored before the ownership check are not migrated:
// the ownership of a device cannot be verified until then.
var errOwnershipNotVerified = errors.New("the ownership of the device cannot be verified yet, the signing records are being migrated")

// errOwnershipLookup is returned when the signing records cannot be loaded to verify the ownership of the device.
var errOwnershipLookup = errors.New("the ownership of the device cannot be verified")

// the intervals of the retries of a failed migration (variables for tests)
var (
	legacyRecordsMinRetryInterval = 10 * time.Second
	legacyRecordsMaxRetryInterval = 10 * time.Minute
)

// legacyRecords is the state of the migration of the signing records stored before the ownership check. The
// ownership check needs the device ID of every active device record and the stored spellings of the owner UUIDs (an
// owner stored in another form than the canonical UUID can no longer sign certificates, so the spellings do not
// change after the migration, as long as no instance of a version before the ownership check stores records).
type legacyRecords struct {
	migrated atomic.Bool
	// ownerSpellings maps the canonical owner UUID to the stored non-canonical spellings of the owner
	ownerSpellings atomic.Pointer[map[string][]string]
	// otherReadings maps a device ID that a consumer reads from the common name of an active record to the record, if
	// the record stores another device ID (a common name stored before the common names were required to be canonical
	// can be read differently by plgd-dev/device and iotivity-lite)
	otherReadings atomic.Pointer[map[string][]otherReading]

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type otherReading struct {
	id         string
	owner      string
	validUntil int64
}

func (l *legacyRecords) otherReadingsOf(deviceID string) []otherReading {
	m := l.otherReadings.Load()
	if m == nil {
		return nil
	}
	return (*m)[deviceID]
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
	readings := make(map[string][]otherReading)
	err = s.store.LoadUUIDCommonNameRecords(ctx, func(sr *store.SigningRecord) error {
		for _, id := range deviceIDReadings(sr.GetCommonName()) {
			if id != sr.GetDeviceId() {
				readings[id] = append(readings[id], otherReading{id: sr.GetId(), owner: sr.GetOwner(), validUntil: sr.GetCredential().GetValidUntilDate()})
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.legacyRecords.otherReadings.Store(&readings)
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
