package mongodb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/plgd-dev/hub/v2/certificate-authority/pb"
	"github.com/plgd-dev/hub/v2/certificate-authority/store"
	pkgMongo "github.com/plgd-dev/hub/v2/pkg/mongodb"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/exp/maps"
)

const signingRecordsCol = "signedCertificateRecords"

var ErrCannotRemoveSigningRecord = errors.New("cannot remove signing record")

func (s *Store) CreateSigningRecord(ctx context.Context, signingRecord *store.SigningRecord) error {
	if err := signingRecord.Validate(); err != nil {
		return err
	}
	_, err := s.Collection(signingRecordsCol).InsertOne(ctx, signingRecord)
	return err
}

func (s *Store) UpdateSigningRecord(ctx context.Context, signingRecord *store.SigningRecord) error {
	if err := signingRecord.Validate(); err != nil {
		return err
	}
	filter := bson.M{pkgMongo.IDKey: signingRecord.GetId()}
	upsert := true
	opts := &options.UpdateOptions{
		Upsert: &upsert,
	}
	_, err := s.Collection(signingRecordsCol).UpdateOne(ctx, filter, bson.M{pkgMongo.Set: signingRecord}, opts)
	return err
}

func toCommonNameQueryFilter(owner, commonName string) bson.D {
	f := bson.D{
		{Key: store.CommonNameKey, Value: commonName},
	}
	if owner != "" {
		f = append(f, bson.E{Key: store.OwnerKey, Value: owner})
	}
	return f
}

func toDeviceIDQueryFilter(owner, deviceID string) bson.D {
	f := bson.D{
		{Key: store.DeviceIDKey, Value: deviceID},
	}
	if owner != "" {
		f = append(f, bson.E{Key: store.OwnerKey, Value: owner})
	}
	return f
}

func toIDQueryFilter(owner, id string) bson.D {
	f := bson.D{
		{Key: pkgMongo.IDKey, Value: id},
	}
	if owner != "" {
		f = append(f, bson.E{Key: store.OwnerKey, Value: owner})
	}
	return f
}

func toSigningRecordsQueryFilter(owner string, queries *store.SigningRecordsQuery) interface{} {
	n := len(queries.GetIdFilter()) + len(queries.GetCommonNameFilter()) + len(queries.GetDeviceIdFilter())
	or := make([]bson.D, 0, n)
	for _, q := range queries.GetIdFilter() {
		or = append(or, toIDQueryFilter(owner, q))
	}
	for _, q := range queries.GetCommonNameFilter() {
		or = append(or, toCommonNameQueryFilter(owner, q))
	}
	for _, q := range queries.GetDeviceIdFilter() {
		or = append(or, toDeviceIDQueryFilter(owner, q))
	}
	switch len(or) {
	case 0:
		if owner == "" {
			return bson.D{}
		}
		return bson.D{
			{Key: store.OwnerKey, Value: owner},
		}
	case 1:
		return or[0]
	}
	return bson.M{pkgMongo.Or: or}
}

func (s *Store) DeleteSigningRecords(ctx context.Context, owner string, query *store.DeleteSigningRecordsQuery) (int64, error) {
	q := store.SigningRecordsQuery{
		IdFilter:       query.GetIdFilter(),
		DeviceIdFilter: query.GetDeviceIdFilter(),
	}
	res, err := s.Collection(signingRecordsCol).DeleteMany(ctx, toSigningRecordsQueryFilter(owner, &q))
	if err != nil {
		return -1, errors.Join(ErrCannotRemoveSigningRecord, err)
	}
	return res.DeletedCount, nil
}

func (s *Store) DeleteNonDeviceExpiredRecords(ctx context.Context, now time.Time) (int64, error) {
	t := now.UnixNano()
	res, err := s.Collection(signingRecordsCol).DeleteMany(ctx, bson.M{
		store.CredentialKey + "." + store.ValidUntilDateKey: bson.M{"$lt": t},
		store.DeviceIDKey: bson.M{pkgMongo.Exists: false},
	})
	if err != nil {
		return -1, errors.Join(ErrCannotRemoveSigningRecord, err)
	}
	return res.DeletedCount, nil
}

func (s *Store) RevokeSigningRecords(ctx context.Context, ownerID string, query *store.RevokeSigningRecordsQuery) (int64, error) {
	now := time.Now().UnixNano()
	// get signing records to be deleted
	type issuersRecord struct {
		ids          []string
		certificates []*store.RevocationListCertificate
	}
	idFilter := make(map[string]struct{})
	irs := make(map[string]issuersRecord)
	err := s.LoadSigningRecords(ctx, ownerID, &pb.GetSigningRecordsRequest{
		IdFilter:       query.GetIdFilter(),
		DeviceIdFilter: query.GetDeviceIdFilter(),
	}, func(v *pb.SigningRecord) error {
		credential := v.GetCredential()
		if credential == nil {
			return nil
		}
		idFilter[v.GetId()] = struct{}{}
		if credential.GetValidUntilDate() <= now {
			return nil
		}
		record := irs[credential.GetIssuerId()]
		record.ids = append(record.ids, v.GetId())
		record.certificates = append(record.certificates, &store.RevocationListCertificate{
			Serial:     credential.GetSerial(),
			ValidUntil: credential.GetValidUntilDate(),
			Revocation: now,
		})
		irs[credential.GetIssuerId()] = record
		return nil
	})
	if err != nil {
		return 0, err
	}

	// add certificates for the signing records to revocation lists
	for issuerID, record := range irs {
		if issuerID == "" {
			// no issuer id - for old records
			continue
		}
		query := store.UpdateRevocationListQuery{
			IssuerID:            issuerID,
			RevokedCertificates: record.certificates,
		}
		_, err := s.UpdateRevocationList(ctx, &query)
		if err != nil {
			return 0, err
		}
	}

	if len(idFilter) == 0 {
		return 0, nil
	}

	// delete the signing records
	return s.DeleteSigningRecords(ctx, ownerID, &pb.DeleteSigningRecordsRequest{
		IdFilter: maps.Keys(idFilter),
	})
}

func (s *Store) LoadSigningRecords(ctx context.Context, owner string, query *store.SigningRecordsQuery, p store.Process[store.SigningRecord]) error {
	col := s.Collection(signingRecordsCol)
	cur, err := col.Find(ctx, toSigningRecordsQueryFilter(owner, query))
	if err != nil {
		if errors.Is(err, mongo.ErrNilDocument) {
			return nil
		}
		return err
	}
	_, err = processCursor(ctx, cur, p)
	return err
}

func (s *Store) BackfillDeviceIDs(ctx context.Context, deviceIDFromCommonName func(commonName string) (string, bool)) (int64, error) {
	noDeviceID := bson.A{
		bson.M{store.DeviceIDKey: bson.M{"$exists": false}},
		bson.M{store.DeviceIDKey: ""},
	}
	col := s.Collection(signingRecordsCol)
	// the common names that consumers can read as a UUID contain "uuid:" (plgd-dev/device reads it in any case at the
	// start, iotivity-lite anywhere)
	// expired records are not used by the ownership check and they are removed by the clean-up of non-device records
	cur, err := col.Find(ctx, bson.M{
		pkgMongo.Or:         noDeviceID,
		store.CommonNameKey: bson.M{"$regex": "uuid:", "$options": "i"},
		store.CredentialKey + "." + store.ValidUntilDateKey: bson.M{"$gt": time.Now().UnixNano()},
	}, options.Find().SetProjection(bson.M{pkgMongo.IDKey: 1, store.CommonNameKey: 1}))
	if err != nil {
		return 0, err
	}
	type record struct {
		ID         string `bson:"_id"`
		CommonName string `bson:"commonName"`
	}
	var records []record
	err = cur.All(ctx, &records)
	if err != nil {
		return 0, err
	}
	var count int64
	var errs []error
	for _, r := range records {
		deviceID, ok := deviceIDFromCommonName(r.CommonName)
		if !ok {
			continue
		}
		res, errU := col.UpdateOne(ctx, bson.M{pkgMongo.IDKey: r.ID, pkgMongo.Or: noDeviceID},
			bson.M{pkgMongo.Set: bson.M{store.DeviceIDKey: deviceID}})
		if errU != nil {
			errs = append(errs, fmt.Errorf("cannot set the device ID of signing record %v: %w", r.ID, errU))
			continue
		}
		count += res.ModifiedCount
	}
	return count, errors.Join(errs...)
}

func (s *Store) LoadUUIDCommonNameRecords(ctx context.Context, p store.Process[store.SigningRecord]) error {
	cur, err := s.Collection(signingRecordsCol).Find(ctx, bson.M{
		store.CommonNameKey: bson.M{"$regex": "uuid:", "$options": "i"},
		store.CredentialKey + "." + store.ValidUntilDateKey: bson.M{"$gt": time.Now().UnixNano()},
	})
	if err != nil {
		return err
	}
	_, err = processCursor(ctx, cur, p)
	return err
}

func (s *Store) LoadOwners(ctx context.Context, p func(owner string) error) error {
	owners, err := s.Collection(signingRecordsCol).Distinct(ctx, store.OwnerKey, bson.M{})
	if err != nil {
		return err
	}
	for _, o := range owners {
		owner, ok := o.(string)
		if !ok {
			continue
		}
		if err = p(owner); err != nil {
			return err
		}
	}
	return nil
}
