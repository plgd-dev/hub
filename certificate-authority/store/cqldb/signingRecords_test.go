package cqldb_test

import (
	"context"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/certificate-authority/pb"
	"github.com/plgd-dev/hub/v2/certificate-authority/store"
	"github.com/plgd-dev/hub/v2/certificate-authority/test"
	hubTest "github.com/plgd-dev/hub/v2/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreInsertSigningRecord(t *testing.T) {
	date := time.Now().Add(time.Hour)
	type args struct {
		sub *store.SigningRecord
	}
	createSigningRecord := &store.SigningRecord{
		Id:           "9d017fad-2961-4fcc-94a9-1e1291a88ffc",
		Owner:        "owner",
		CommonName:   "commonName",
		PublicKey:    "publicKey",
		CreationDate: date.UnixNano(),
		Credential: &pb.CredentialStatus{
			CertificatePem: "certificate",
			Date:           date.UnixNano() - 1,
			ValidUntilDate: date.UnixNano() - 1,
			Serial:         big.NewInt(42).String(),
			IssuerId:       "42424242-4242-4242-4242-424242424242",
		},
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "invalid ID",
			args: args{
				sub: &store.SigningRecord{
					// Id: "deviceIDnotFound",
					Owner:      "owner",
					CommonName: "commonName",
					Credential: &pb.CredentialStatus{
						CertificatePem: "certificate",
						Date:           date.UnixNano(),
						ValidUntilDate: date.UnixNano(),
						Serial:         big.NewInt(42).String(),
						IssuerId:       "42424242-4242-4242-4242-424242424242",
					},
				},
			},
			wantErr: true,
		},
		{
			name: "first insert",
			args: args{
				sub: createSigningRecord,
			},
		},
		{
			name: "second insert - fails",
			args: args{
				createSigningRecord,
			},
			wantErr: true,
		},
	}

	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()

	ctx := context.Background()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := s.CreateSigningRecord(ctx, tt.args.sub)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestStoreUpdateSigningRecord(t *testing.T) {
	date := time.Now().Add(time.Hour)
	date1 := date.Add(time.Hour)
	type args struct {
		sub *store.SigningRecord
	}
	createSigningRecord := &store.SigningRecord{
		Id:           "9d017fad-2961-4fcc-94a9-1e1291a88ffc",
		Owner:        "owner",
		CommonName:   "commonName",
		PublicKey:    "publicKey",
		CreationDate: date.UnixNano(),
		Credential: &pb.CredentialStatus{
			CertificatePem: "certificate",
			Date:           date.UnixNano() - 1,
			ValidUntilDate: date.UnixNano() - 1,
			Serial:         big.NewInt(42).String(),
			IssuerId:       "42424242-4242-4242-4242-424242424242",
		},
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "invalid ID",
			args: args{
				sub: &store.SigningRecord{
					// Id: "deviceIDnotFound",
					Owner:      "owner",
					CommonName: "commonName",
					Credential: &pb.CredentialStatus{
						CertificatePem: "certificate",
						Date:           date.UnixNano(),
						ValidUntilDate: date.UnixNano(),
						Serial:         big.NewInt(42).String(),
						IssuerId:       "42424242-4242-4242-4242-424242424242",
					},
				},
			},
			wantErr: true,
		},
		{
			name: "first update",
			args: args{
				sub: &store.SigningRecord{
					Id:           createSigningRecord.GetId(),
					Owner:        createSigningRecord.GetOwner(),
					CommonName:   createSigningRecord.GetCommonName(),
					PublicKey:    createSigningRecord.GetPublicKey(),
					CreationDate: date.UnixNano(),
					Credential: &pb.CredentialStatus{
						CertificatePem: "certificate",
						Date:           date.UnixNano(),
						ValidUntilDate: date.UnixNano(),
						Serial:         big.NewInt(42).String(),
						IssuerId:       "42424242-4242-4242-4242-424242424242",
					},
				},
			},
		},
		{
			name: "second update",
			args: args{
				sub: &store.SigningRecord{
					Id:           createSigningRecord.GetId(),
					Owner:        createSigningRecord.GetOwner(),
					CommonName:   createSigningRecord.GetCommonName(),
					PublicKey:    createSigningRecord.GetPublicKey(),
					CreationDate: date.UnixNano(),
					Credential: &pb.CredentialStatus{
						CertificatePem: "certificate1",
						Date:           date1.UnixNano(),
						ValidUntilDate: date1.UnixNano(),
						Serial:         big.NewInt(43).String(),
						IssuerId:       "42424242-4242-4242-4242-424242424242",
					},
				},
			},
		},
	}

	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()

	ctx := context.Background()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := s.UpdateSigningRecord(ctx, tt.args.sub)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			var h testSigningRecordHandler
			err = s.LoadSigningRecords(ctx, tt.args.sub.GetOwner(), &pb.GetSigningRecordsRequest{
				IdFilter: []string{tt.args.sub.GetId()},
			}, h.process)
			require.NoError(t, err)
			require.Len(t, h.lcs, 1)
			hubTest.CheckProtobufs(t, tt.args.sub, h.lcs[0], hubTest.RequireToCheckFunc(require.Equal))
		})
	}
}

func TestStoreDeleteSigningRecord(t *testing.T) {
	const id1 = "9d017fad-2961-4fcc-94a9-1e1291a88ffc"
	deviceID1 := hubTest.GenerateDeviceIDbyIdx(1)
	const id2 = "9d017fad-2961-4fcc-94a9-1e1291a88ffd"
	deviceID2 := hubTest.GenerateDeviceIDbyIdx(2)
	const id3 = "9d017fad-2961-4fcc-94a9-1e1291a88ffe"
	deviceID3 := hubTest.GenerateDeviceIDbyIdx(3)
	const owner = "owner"
	const owner1 = "owner1"
	date := time.Now().Add(time.Hour)
	type args struct {
		owner string
		query *store.DeleteSigningRecordsQuery
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
		want    int64
	}{
		{
			name: "invalid Id",
			args: args{
				owner: owner,
				query: &store.DeleteSigningRecordsQuery{
					IdFilter: []string{uuid.Nil.String()},
				},
			},
			want: 0,
		},
		{
			name: "invalid owner",
			args: args{
				owner: "owner1",
				query: &store.DeleteSigningRecordsQuery{
					IdFilter: []string{id1},
				},
			},
			want: 0,
		},
		{
			name: "valid - by deviceID",
			args: args{
				owner: owner,
				query: &store.DeleteSigningRecordsQuery{
					DeviceIdFilter: []string{deviceID1},
				},
			},
			want: 1,
		},
		{
			name: "valid - by id",
			args: args{
				owner: owner,
				query: &store.DeleteSigningRecordsQuery{
					IdFilter: []string{id2},
				},
			},
			want: 1,
		},
		{
			name: "valid - empty",
			args: args{
				owner: owner,
				query: &store.DeleteSigningRecordsQuery{},
			},
			want: 0,
		},
		{
			name: "valid - by owner",
			args: args{
				owner: owner1,
				query: &store.DeleteSigningRecordsQuery{},
			},
			want: 1,
		},
	}

	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()

	ctx := context.Background()
	err := s.CreateSigningRecord(ctx, &store.SigningRecord{
		Id:           id1,
		Owner:        owner,
		CommonName:   "commonName",
		PublicKey:    "publicKey",
		DeviceId:     deviceID1,
		CreationDate: date.UnixNano(),
		Credential: &pb.CredentialStatus{
			CertificatePem: "certificate",
			Date:           date.UnixNano(),
			ValidUntilDate: date.UnixNano(),
			Serial:         big.NewInt(42).String(),
			IssuerId:       "42424242-4242-4242-4242-424242424242",
		},
	})
	require.NoError(t, err)
	err = s.CreateSigningRecord(ctx, &store.SigningRecord{
		Id:           id2,
		Owner:        owner,
		CommonName:   "commonName",
		PublicKey:    "publicKey",
		DeviceId:     deviceID2,
		CreationDate: date.UnixNano(),
		Credential: &pb.CredentialStatus{
			CertificatePem: "certificate",
			Date:           date.UnixNano(),
			ValidUntilDate: date.UnixNano(),
			Serial:         big.NewInt(43).String(),
			IssuerId:       "42424242-4242-4242-4242-424242424242",
		},
	})
	require.NoError(t, err)
	err = s.CreateSigningRecord(ctx, &store.SigningRecord{
		Id:           id3,
		Owner:        owner1,
		CommonName:   "commonName",
		PublicKey:    "publicKey",
		DeviceId:     deviceID3,
		CreationDate: date.UnixNano(),
		Credential: &pb.CredentialStatus{
			CertificatePem: "certificate",
			Date:           date.UnixNano(),
			ValidUntilDate: date.UnixNano(),
			Serial:         big.NewInt(44).String(),
			IssuerId:       "42424242-4242-4242-4242-424242424242",
		},
	})
	require.NoError(t, err)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := s.DeleteSigningRecords(ctx, tt.args.owner, tt.args.query)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, n)
		})
	}
}

func TestStoreDeleteExpiredRecords(t *testing.T) {
	const id = "9d017fad-2961-4fcc-94a9-1e1291a88ffc"
	date := time.Now().Add(time.Second * 2)

	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()

	ctx := context.Background()
	err := s.CreateSigningRecord(ctx, &store.SigningRecord{
		Id:           id,
		Owner:        "owner",
		CommonName:   "commonName",
		PublicKey:    "publicKey",
		CreationDate: date.UnixNano(),
		Credential: &pb.CredentialStatus{
			CertificatePem: "certificate",
			Date:           date.UnixNano(),
			ValidUntilDate: date.UnixNano(),
			Serial:         big.NewInt(42).String(),
			IssuerId:       "42424242-4242-4242-4242-424242424242",
		},
	})
	require.NoError(t, err)
	var h testSigningRecordHandler
	err = s.LoadSigningRecords(ctx, "owner", nil, h.process)
	require.NoError(t, err)
	require.Len(t, h.lcs, 1)
	time.Sleep(time.Second * 3)
	_, err = s.DeleteNonDeviceExpiredRecords(ctx, time.Now())
	require.Error(t, err)
	require.Equal(t, store.ErrNotSupported, err)
	var h1 testSigningRecordHandler
	err = s.LoadSigningRecords(ctx, "owner", nil, h1.process)
	require.NoError(t, err)
	require.Empty(t, h1.lcs)
}

type testSigningRecordHandler struct {
	lcs pb.SigningRecords
}

func (h *testSigningRecordHandler) process(sr *store.SigningRecord) (err error) {
	h.lcs = append(h.lcs, sr)
	return nil
}

func TestStoreLoadSigningRecords(t *testing.T) {
	const id = "9d017fad-2961-4fcc-94a9-1e1291a88ffc"
	const id1 = "9d017fad-2961-4fcc-94a9-1e1291a88ffd"
	const id2 = "9d017fad-2961-4fcc-94a9-1e1291a88ffe"
	date := time.Now().Add(time.Hour)
	upds := pb.SigningRecords{
		{
			Id:           id,
			Owner:        "owner",
			CommonName:   "commonName",
			PublicKey:    "publicKey",
			DeviceId:     hubTest.GenerateDeviceIDbyIdx(1),
			CreationDate: date.UnixNano(),
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           date.UnixNano(),
				ValidUntilDate: date.UnixNano(),
				Serial:         big.NewInt(42).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		},
		{
			Id:           id1,
			Owner:        "owner",
			CommonName:   "commonName1",
			CreationDate: date.UnixNano(),
			PublicKey:    "publicKey",
			DeviceId:     hubTest.GenerateDeviceIDbyIdx(2),
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           date.UnixNano(),
				ValidUntilDate: date.UnixNano(),
				Serial:         big.NewInt(43).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		},
		{
			Id:           id2,
			Owner:        "owner",
			CommonName:   "commonName2",
			CreationDate: date.UnixNano(),
			PublicKey:    "publicKey",
			DeviceId:     hubTest.GenerateDeviceIDbyIdx(3),
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           date.UnixNano(),
				ValidUntilDate: date.UnixNano(),
				Serial:         big.NewInt(44).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		},
	}

	lcs := upds

	type args struct {
		owner string
		query *store.SigningRecordsQuery
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
		want    pb.SigningRecords
	}{
		{
			name: "all",
			args: args{
				query: nil,
			},
			want: lcs,
		},
		{
			name: "id",
			args: args{
				owner: "owner",
				query: &store.SigningRecordsQuery{IdFilter: []string{lcs[1].GetId()}},
			},
			want: []*store.SigningRecord{lcs[1]},
		},
		{
			name: "commonName",
			args: args{
				owner: "owner",
				query: &store.SigningRecordsQuery{CommonNameFilter: []string{lcs[1].GetCommonName()}},
			},
			want: []*store.SigningRecord{lcs[1]},
		},
		{
			name: "DeviceID",
			args: args{
				owner: "owner",
				query: &store.SigningRecordsQuery{DeviceIdFilter: []string{lcs[1].GetDeviceId()}},
			},
			want: []*store.SigningRecord{lcs[1]},
		},
		{
			name: "id - another owner",
			args: args{
				owner: "another owner",
				query: &store.SigningRecordsQuery{IdFilter: []string{lcs[1].GetId()}},
			},
			want: []*store.SigningRecord{lcs[1]},
		},
		{
			name: "multiple queries",
			args: args{
				owner: "owner",
				query: &store.SigningRecordsQuery{IdFilter: []string{lcs[0].GetId(), lcs[2].GetId()}},
			},
			want: []*store.SigningRecord{lcs[0], lcs[2]},
		},
		{
			name: "all records",
			args: args{
				owner: "",
			},
			want: lcs,
		},
		{
			name: "not found",
			args: args{
				owner: "owner",
				query: &store.SigningRecordsQuery{IdFilter: []string{uuid.Nil.String()}},
			},
		},
		{
			name: "multiple queries with crossing data",
			args: args{
				owner: "owner",
				query: &store.SigningRecordsQuery{
					IdFilter:       []string{lcs[0].GetId(), lcs[2].GetId()},
					DeviceIdFilter: []string{lcs[0].GetDeviceId()},
				},
			},
			want: []*store.SigningRecord{lcs[0], lcs[2]},
		},
	}

	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()

	ctx := context.Background()
	for _, l := range upds {
		err := s.CreateSigningRecord(ctx, l)
		require.NoError(t, err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var h testSigningRecordHandler
			err := s.LoadSigningRecords(ctx, "owner", tt.args.query, h.process)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, h.lcs, len(tt.want))
			h.lcs.Sort()
			tt.want.Sort()

			for i := range h.lcs {
				hubTest.CheckProtobufs(t, tt.want[i], h.lcs[i], hubTest.RequireToCheckFunc(require.Equal))
			}
		})
	}
}

func BenchmarkSigningRecords(b *testing.B) {
	data := make([]*store.SigningRecord, 0, 5001)
	date := time.Now().Add(time.Hour)
	dataCap := cap(data)
	for i := range dataCap {
		data = append(data, &store.SigningRecord{
			Id:           hubTest.GenerateDeviceIDbyIdx(i),
			Owner:        "owner",
			CommonName:   "commonName" + strconv.Itoa(i),
			CreationDate: date.UnixNano(),
			PublicKey:    "publicKey",
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           date.UnixNano(),
				ValidUntilDate: date.UnixNano(),
				Serial:         big.NewInt(42).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		})
	}

	ctx := context.Background()
	b.ResetTimer()
	s, cleanUpStore := test.NewCQLStore(b)
	defer cleanUpStore()
	for range uint32(b.N) {
		b.StopTimer()
		err := s.ClearTable(ctx)
		require.NoError(b, err)
		b.StartTimer()
		func() {
			var wg sync.WaitGroup
			wg.Add(len(data))
			for _, l := range data {
				go func(l *pb.SigningRecord) {
					defer wg.Done()
					err := s.UpdateSigningRecord(ctx, l)
					assert.NoError(b, err)
				}(l)
			}
			wg.Wait()
		}()
	}
}

func TestStoreBackfillDeviceIDs(t *testing.T) {
	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()
	ctx := context.Background()

	deviceID := "9d017fad-2961-4fcc-94a9-1e1291a88ffd"
	newRecord := func(id, commonName string) *store.SigningRecord {
		return &store.SigningRecord{
			Id:           id,
			Owner:        "owner",
			CommonName:   commonName,
			PublicKey:    "publicKey",
			CreationDate: time.Now().UnixNano(),
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           time.Now().UnixNano(),
				ValidUntilDate: time.Now().Add(time.Hour).UnixNano(),
				Serial:         big.NewInt(42).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		}
	}
	// a record stored without the device ID, its common name is read as the UUID by consumers
	require.NoError(t, s.UpdateSigningRecord(ctx, newRecord("9d017fad-2961-4fcc-94a9-1e1291a88ff1", "UUID:9D017FAD-2961-4FCC-94A9-1E1291A88FFD")))
	// a record whose common name is not a UUID
	require.NoError(t, s.UpdateSigningRecord(ctx, newRecord("9d017fad-2961-4fcc-94a9-1e1291a88ff2", "uuid:not-a-uuid")))

	deviceIDFromCommonName := func(commonName string) (string, bool) {
		if strings.EqualFold(commonName, "uuid:"+deviceID) {
			return deviceID, true
		}
		return "", false
	}
	n, err := s.BackfillDeviceIDs(ctx, deviceIDFromCommonName)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	var found []*store.SigningRecord
	err = s.LoadSigningRecords(ctx, "", &store.SigningRecordsQuery{DeviceIdFilter: []string{deviceID}}, func(sr *store.SigningRecord) error {
		found = append(found, sr)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.Equal(t, "9d017fad-2961-4fcc-94a9-1e1291a88ff1", found[0].GetId())
	require.Equal(t, deviceID, found[0].GetDeviceId())

	// the records are not updated again
	n, err = s.BackfillDeviceIDs(ctx, deviceIDFromCommonName)
	require.NoError(t, err)
	require.Equal(t, int64(0), n)
}

func TestStoreLoadSigningRecordsSameIDOfOwners(t *testing.T) {
	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()
	ctx := context.Background()

	// the ID is computed from the common name and the public key: the records of two owners have the same ID
	const id = "9d017fad-2961-4fcc-94a9-1e1291a88ff3"
	const deviceID = "9d017fad-2961-4fcc-94a9-1e1291a88ffd"
	owners := []string{"a-owner", "b-owner"}
	for _, owner := range owners {
		require.NoError(t, s.UpdateSigningRecord(ctx, &store.SigningRecord{
			Id:           id,
			Owner:        owner,
			CommonName:   "uuid:" + deviceID,
			DeviceId:     deviceID,
			PublicKey:    "publicKey",
			CreationDate: time.Now().UnixNano(),
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           time.Now().UnixNano(),
				ValidUntilDate: time.Now().Add(time.Hour).UnixNano(),
				Serial:         big.NewInt(42).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		}))
	}

	// the lookup across owners returns the record of each owner
	var found []string
	err := s.LoadSigningRecords(ctx, "", &store.SigningRecordsQuery{DeviceIdFilter: []string{deviceID}}, func(sr *store.SigningRecord) error {
		found = append(found, sr.GetOwner())
		return nil
	})
	require.NoError(t, err)
	require.ElementsMatch(t, owners, found)
}

func TestStoreLoadOwners(t *testing.T) {
	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()
	ctx := context.Background()

	ids := []string{"9d017fad-2961-4fcc-94a9-1e1291a88ff5", "9d017fad-2961-4fcc-94a9-1e1291a88ff6", "9d017fad-2961-4fcc-94a9-1e1291a88ff7"}
	owners := []string{"owner", "9D017FAD-2961-4FCC-94A9-1E1291A88FFD", "owner"}
	for i, id := range ids {
		require.NoError(t, s.UpdateSigningRecord(ctx, &store.SigningRecord{
			Id:           id,
			Owner:        owners[i],
			CommonName:   "commonName" + id,
			PublicKey:    "publicKey",
			CreationDate: time.Now().UnixNano(),
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           time.Now().UnixNano(),
				ValidUntilDate: time.Now().Add(time.Hour).UnixNano(),
				Serial:         big.NewInt(42).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		}))
	}
	var got []string
	err := s.LoadOwners(ctx, func(owner string) error {
		got = append(got, owner)
		return nil
	})
	require.NoError(t, err)
	// every owner is returned once, in the stored spelling
	require.ElementsMatch(t, []string{"owner", "9D017FAD-2961-4FCC-94A9-1E1291A88FFD"}, got)

	// an error of the callback stops the loading
	errStop := errors.New("stop")
	err = s.LoadOwners(ctx, func(string) error {
		return errStop
	})
	require.ErrorIs(t, err, errStop)
}

func TestStoreLoadUUIDCommonNameRecords(t *testing.T) {
	s, cleanUpStore := test.NewCQLStore(t)
	defer cleanUpStore()
	ctx := context.Background()

	newRecord := func(id, commonName string, validUntil time.Time) *store.SigningRecord {
		return &store.SigningRecord{
			Id:           id,
			Owner:        "owner",
			CommonName:   commonName,
			PublicKey:    "publicKey",
			CreationDate: time.Now().UnixNano(),
			Credential: &pb.CredentialStatus{
				CertificatePem: "certificate",
				Date:           time.Now().UnixNano(),
				ValidUntilDate: validUntil.UnixNano(),
				Serial:         big.NewInt(42).String(),
				IssuerId:       "42424242-4242-4242-4242-424242424242",
			},
		}
	}
	active := time.Now().Add(time.Hour)
	require.NoError(t, s.UpdateSigningRecord(ctx, newRecord("9d017fad-2961-4fcc-94a9-1e1291a88ff8", "device UUID:x", active)))
	require.NoError(t, s.UpdateSigningRecord(ctx, newRecord("9d017fad-2961-4fcc-94a9-1e1291a88ff9", "not a device", active)))
	// a record without a device ID is stored with the TTL of its certificate, an expired one must be a device record
	expired := newRecord("9d017fad-2961-4fcc-94a9-1e1291a88ffa", "uuid:9d017fad-2961-4fcc-94a9-1e1291a88ffb", time.Now().Add(-time.Hour))
	expired.DeviceId = "9d017fad-2961-4fcc-94a9-1e1291a88ffb"
	require.NoError(t, s.UpdateSigningRecord(ctx, expired))

	var got []string
	err := s.LoadUUIDCommonNameRecords(ctx, func(sr *store.SigningRecord) error {
		got = append(got, sr.GetId())
		return nil
	})
	require.NoError(t, err)
	// only the active records whose common name contains "uuid:" in any case
	require.Equal(t, []string{"9d017fad-2961-4fcc-94a9-1e1291a88ff8"}, got)
}
