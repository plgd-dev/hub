package grpc

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/certificate-authority/pb"
	"github.com/plgd-dev/hub/v2/certificate-authority/store"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// failingBackfillStore fails the backfill until it is allowed to succeed.
type failingBackfillStore struct {
	*memStore
	fail  atomic.Bool
	calls atomic.Int32
}

func (s *failingBackfillStore) BackfillDeviceIDs(ctx context.Context, deviceIDFromCommonName func(string) (string, bool)) (int64, error) {
	s.calls.Add(1)
	if s.fail.Load() {
		return 0, errors.New("store unavailable")
	}
	return s.memStore.BackfillDeviceIDs(ctx, deviceIDFromCommonName)
}

// storeLegacyRecord stores an active record "legacy" as it was stored before the ownership check.
func storeLegacyRecord(s *memStore, owner, commonName string) {
	const id = "legacy"
	s.records[id] = &store.SigningRecord{
		Id:         id,
		Owner:      owner,
		CommonName: commonName,
		Credential: &pb.CredentialStatus{
			ValidUntilDate: time.Now().Add(time.Hour).UnixNano(),
		},
	}
}

func TestSignBeforeLegacyRecordsMigrated(t *testing.T) {
	oldMin, oldMax := legacyRecordsMinRetryInterval, legacyRecordsMaxRetryInterval
	legacyRecordsMinRetryInterval, legacyRecordsMaxRetryInterval = 10*time.Millisecond, 20*time.Millisecond
	defer func() {
		legacyRecordsMinRetryInterval, legacyRecordsMaxRetryInterval = oldMin, oldMax
	}()
	for name, fn := range testSignFuncs {
		t.Run(name, func(t *testing.T) {
			s := &failingBackfillStore{memStore: newMemStore()}
			s.fail.Store(true)
			deviceID := uuid.NewString()
			owner1 := uuid.NewString()
			// an active record of another owner whose device ID is set by the migration
			storeLegacyRecord(s.memStore, owner1, "x uuid:"+deviceID)
			ca := newTestCertificateAuthorityServer(t, newMemStore(), uuid.NewString())
			ca.store = s
			ca.legacyRecords.migrated.Store(false)
			ca.startLegacyRecordsMigration()
			defer ca.stopLegacyRecordsMigration()
			o := &ownershipTest{t: t, s: s.memStore, ca: ca, fn: fn, keys: make(map[string]*ecdsa.PrivateKey)}

			// the ownership of a device cannot be verified until the records are migrated
			err := o.sign("owner-2", "uuid:"+deviceID)
			require.Error(t, err)
			require.Equal(t, codes.Unavailable, status.Code(err))
			// the own owner UUID is signed
			require.NoError(t, o.sign("9d017fad-2961-4fcc-94a9-1e1291a88ffd", "uuid:9d017fad-2961-4fcc-94a9-1e1291a88ffd"))

			// the migration is retried until it succeeds
			s.fail.Store(false)
			require.Eventually(t, ca.legacyRecords.migrated.Load, time.Second, 5*time.Millisecond)
			require.Greater(t, s.calls.Load(), int32(1))
			require.Equal(t, deviceID, s.records["legacy"].GetDeviceId())
			err = o.sign("owner-2", "uuid:"+deviceID)
			require.Error(t, err)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.NoError(t, o.sign(owner1, "uuid:"+deviceID))
		})
	}
}

// blockingBackfillStore blocks the backfill until it is released or canceled.
type blockingBackfillStore struct {
	*memStore
	release chan struct{}
}

func (s *blockingBackfillStore) BackfillDeviceIDs(ctx context.Context, deviceIDFromCommonName func(string) (string, bool)) (int64, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-s.release:
		return s.memStore.BackfillDeviceIDs(ctx, deviceIDFromCommonName)
	}
}

func TestStartIsNotBlockedByLegacyRecordsMigration(t *testing.T) {
	oldWait := legacyRecordsStartWait
	legacyRecordsStartWait = 10 * time.Millisecond
	defer func() {
		legacyRecordsStartWait = oldWait
	}()
	start := func() (*CertificateAuthorityServer, *blockingBackfillStore) {
		s := &blockingBackfillStore{memStore: newMemStore(), release: make(chan struct{})}
		ca := newTestCertificateAuthorityServer(t, newMemStore(), uuid.NewString())
		ca.store = s
		ca.legacyRecords.migrated.Store(false)
		ca.startLegacyRecordsMigration()
		return ca, s
	}

	// the migration continues after the start
	ca, s := start()
	defer ca.stopLegacyRecordsMigration()
	require.False(t, ca.legacyRecords.migrated.Load())
	close(s.release)
	require.Eventually(t, ca.legacyRecords.migrated.Load, 5*time.Second, time.Millisecond)

	// the migration is canceled when the service is closed
	ca, _ = start()
	ca.stopLegacyRecordsMigration()
	require.False(t, ca.legacyRecords.migrated.Load())
}

func TestSignLegacyOwnerInMixedCase(t *testing.T) {
	for name, fn := range testSignFuncs {
		t.Run(name, func(t *testing.T) {
			s := newMemStore()
			// the first group contains letters, so the owner stored in upper case differs from the canonical one
			const victim = "9d017fad-2961-4fcc-94a9-1e1291a88ffd"
			mixed := strings.ToUpper(victim[:8]) + victim[8:]
			// a record of an owner stored in mixed case with a common name which is not a device
			storeLegacyRecord(s, mixed, victim)
			o := &ownershipTest{t: t, s: s, ca: newTestCertificateAuthorityServer(t, s, uuid.NewString()), fn: fn, keys: make(map[string]*ecdsa.PrivateKey)}
			require.Empty(t, s.records["legacy"].GetDeviceId())
			// the owner UUID of the owner stored in mixed case is not signed for another owner
			require.Error(t, o.sign("owner-2", "uuid:"+victim))
			// the owner stored in mixed case cannot sign anymore
			require.Error(t, o.sign(mixed, "uuid:"+victim))
			// the canonical owner signs its owner UUID
			require.NoError(t, o.sign(victim, "uuid:"+victim))
		})
	}
}

func TestDeviceIDFromCommonName(t *testing.T) {
	const id = "9d017fad-2961-4fcc-94a9-1e1291a88ffd"
	tests := []struct {
		name       string
		commonName string
		want       string
		wantOK     bool
	}{
		{name: "canonical", commonName: "uuid:" + id, want: id, wantOK: true},
		{name: "upper case", commonName: "UUID:" + strings.ToUpper(id), want: id, wantOK: true},
		{name: "braces", commonName: "uuid:{" + id + "}", want: id, wantOK: true},
		{name: "prefix before uuid", commonName: "device uuid:" + id, want: id, wantOK: true},
		{name: "suffix after uuid", commonName: "uuid:" + id + " suffix", want: id, wantOK: true},
		{name: "without hyphens and with a suffix", commonName: "x uuid:9d017fad29614fcc94a91e1291a88ffd----", want: id, wantOK: true},
		{name: "hyphens anywhere", commonName: "xuuid:9d01-7fad29614fcc94a91e1291a88ffd---", want: id, wantOK: true},
		{name: "upper case prefix after a text", commonName: "x UUID:" + id},
		{name: "too short", commonName: "x uuid:" + id[:35]},
		// iotivity-lite reads a UUID with missing digits as a UUID with zero bytes at the end
		{name: "missing digits", commonName: "x uuid:9d017fad-2961-4fcc-94a9-1e1291a8----", want: "9d017fad-2961-4fcc-94a9-1e1291a80000", wantOK: true},
		{name: "hyphens only", commonName: "x uuid:" + strings.Repeat("-", 36)},
		{name: "wildcard", commonName: "x uuid:*\x00" + strings.Repeat("-", 34), want: "2a000000-0000-0000-0000-000000000000", wantOK: true},
		{name: "too many digits", commonName: "x uuid:9d017fad29614fcc94a91e1291a88ffd0000"},
		{name: "not a uuid", commonName: "uuid:not-a-uuid"},
		{name: "empty", commonName: ""},
		{name: "prefix only", commonName: "uuid:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := DeviceIDFromCommonName(tt.commonName)
			require.Equal(t, tt.wantOK, ok)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestSignLegacyRecordReadDifferently(t *testing.T) {
	for name, fn := range testSignFuncs {
		t.Run(name, func(t *testing.T) {
			s := newMemStore()
			deviceID := uuid.NewString()
			commonName := "uuid:{" + deviceID + "}"
			// plgd-dev/device reads the device ID, iotivity-lite reads another UUID from the common name
			iotivityID, ok := iotivityCommonNameUUID(commonName)
			require.True(t, ok)
			require.NotEqual(t, deviceID, iotivityID.String())
			owner1 := uuid.NewString()
			storeLegacyRecord(s, owner1, commonName)
			s.records["legacy"].DeviceId = deviceID
			o := &ownershipTest{t: t, s: s, ca: newTestCertificateAuthorityServer(t, s, uuid.NewString()), fn: fn, keys: make(map[string]*ecdsa.PrivateKey)}
			// both UUIDs belong to the owner of the record
			require.Error(t, o.sign("owner-2", "uuid:"+deviceID))
			require.Error(t, o.sign("owner-2", "uuid:"+iotivityID.String()))
			require.NoError(t, o.sign(owner1, "uuid:"+iotivityID.String()))

			// the UUIDs are released when the records of the owner are deleted
			s.mutex.Lock()
			for id, r := range s.records {
				if r.GetOwner() == owner1 {
					delete(s.records, id)
				}
			}
			s.mutex.Unlock()
			require.NoError(t, o.sign("owner-2", "uuid:"+iotivityID.String()))
		})
	}
}

func TestSignLegacyRecordReadByIotivityOnly(t *testing.T) {
	for name, fn := range testSignFuncs {
		t.Run(name, func(t *testing.T) {
			s := newMemStore()
			owner1 := uuid.NewString()
			// only iotivity-lite reads a UUID (with zero bytes at the end) from the common name
			storeLegacyRecord(s, owner1, "x uuid:9d017fad-2961-4fcc-94a9-1e1291a8----")
			o := &ownershipTest{t: t, s: s, ca: newTestCertificateAuthorityServer(t, s, uuid.NewString()), fn: fn, keys: make(map[string]*ecdsa.PrivateKey)}
			const deviceID = "9d017fad-2961-4fcc-94a9-1e1291a80000"
			// the migration sets the device ID read by iotivity-lite
			require.Equal(t, deviceID, s.records["legacy"].GetDeviceId())
			require.Error(t, o.sign("owner-2", "uuid:"+deviceID))
			require.NoError(t, o.sign(owner1, "uuid:"+deviceID))
		})
	}
}

// failingLoadStore fails to load the signing records of the queries selected by fail.
type failingLoadStore struct {
	*memStore
	fail func(owner string, query *store.SigningRecordsQuery) bool
}

func (s *failingLoadStore) LoadSigningRecords(ctx context.Context, owner string, query *store.SigningRecordsQuery, h store.Process[store.SigningRecord]) error {
	if s.fail(owner, query) {
		return errors.New("store unavailable")
	}
	return s.memStore.LoadSigningRecords(ctx, owner, query, h)
}

func TestSignOwnershipLookupFails(t *testing.T) {
	isOwnerLookup := func(owner string, q *store.SigningRecordsQuery) bool {
		return owner != "" && len(q.GetIdFilter()) == 0 && len(q.GetDeviceIdFilter()) == 0 && len(q.GetCommonNameFilter()) == 0
	}
	isOtherReadingLookup := func(_ string, q *store.SigningRecordsQuery) bool {
		return len(q.GetIdFilter()) > 0
	}
	isDeviceIDLookup := func(owner string, q *store.SigningRecordsQuery) bool {
		return owner == "" && len(q.GetDeviceIdFilter()) > 0
	}
	lookups := map[string]func(string, *store.SigningRecordsQuery) bool{
		"ownerUUID":    isOwnerLookup,
		"otherReading": isOtherReadingLookup,
		"deviceID":     isDeviceIDLookup,
	}
	for name, fn := range testSignFuncs {
		for lookupName, fail := range lookups {
			t.Run(name+"/"+lookupName, func(t *testing.T) {
				s := newMemStore()
				deviceID := uuid.NewString()
				commonName := "uuid:{" + deviceID + "}"
				// iotivity-lite reads another UUID from the common name of the legacy record, so the UUID has another
				// reading which is looked up
				iotivityID, ok := iotivityCommonNameUUID(commonName)
				require.True(t, ok)
				owner1 := uuid.NewString()
				storeLegacyRecord(s, owner1, commonName)
				s.records["legacy"].DeviceId = deviceID
				ca := newTestCertificateAuthorityServer(t, s, uuid.NewString())
				ca.store = &failingLoadStore{memStore: s, fail: fail}
				o := &ownershipTest{t: t, s: s, ca: ca, fn: fn, keys: make(map[string]*ecdsa.PrivateKey)}
				// the client can retry the request when the ownership cannot be verified
				signedID := iotivityID.String()
				if lookupName == "deviceID" {
					// a UUID without another reading, the lookup by the device ID is reached
					signedID = uuid.NewString()
				}
				err := o.sign(uuid.NewString(), "uuid:"+signedID)
				require.Error(t, err)
				require.Equal(t, codes.Unavailable, status.Code(err))
			})
		}
	}
}
