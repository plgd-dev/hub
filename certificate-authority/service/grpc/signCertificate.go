package grpc

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/certificate-authority/pb"
	"github.com/plgd-dev/hub/v2/certificate-authority/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *CertificateAuthorityServer) validateRequest(csr []byte) error {
	infoData, err := getInfoData(csr)
	if err != nil {
		return err
	}
	if infoData.CertificateCommonNameID == s.hubID {
		return fmt.Errorf("common name contains same value as hub id(%v)", s.hubID)
	}
	return validateCommonNameUUID(infoData.CertificateCommonName, s.hubID)
}

// commonNameUUID returns the UUID of a common name in the form uuid:<UUID>, parsed the same way as the
// consumers of the certificates (devices, coap-gateway) parse it: the prefix is case-insensitive and any
// form accepted by uuid.Parse is allowed.
func commonNameUUID(commonName string) (uuid.UUID, bool) {
	parts := strings.Split(commonName, ":")
	if len(parts) != 2 || !strings.EqualFold(parts[0], "uuid") {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(parts[1])
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

// iotivityCommonNameUUIDString returns the 36 characters after the first "uuid:" in the common name, as iotivity-lite
// reads them (up to a NUL character).
func iotivityCommonNameUUIDString(commonName string) (string, bool) {
	const prefix = "uuid:"
	const uuidStrLen = 36
	i := strings.Index(commonName, prefix)
	if i < 0 || len(commonName)-i-len(prefix) < uuidStrLen {
		return "", false
	}
	str := commonName[i+len(prefix) : i+len(prefix)+uuidStrLen]
	if n := strings.IndexByte(str, 0); n >= 0 {
		str = str[:n]
	}
	return str, true
}

// iotivityHexValue returns the value of a character as oc_str_to_uuid decodes it: a letter which is not a hex digit is
// 0, another character is taken as a decimal digit.
func iotivityHexValue(ch byte) byte {
	switch {
	case ch >= 'a' && ch <= 'f':
		return ch - 'a' + 0x0a
	case ch >= 'A' && ch <= 'F':
		return ch - 'A' + 0x0a
	case (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z'):
		return 0
	default:
		return ch - '0'
	}
}

// iotivityCommonNameUUID returns the UUID that iotivity-lite reads from a common name: the 36 characters after the first
// "uuid:" in the common name are decoded by oc_str_to_uuid ('-' is skipped, the other characters are taken as hex
// digits, so a malformed UUID can be read too, and the missing bytes of a short UUID are zero). A UUID with too many
// digits is not decoded by iotivity-lite and the nil UUID is not a device.
func iotivityCommonNameUUID(commonName string) (uuid.UUID, bool) {
	str, ok := iotivityCommonNameUUIDString(commonName)
	if !ok {
		return uuid.Nil, false
	}
	var id uuid.UUID
	if str == "*" {
		// the wildcard UUID of iotivity-lite
		id[0] = '*'
		return id, true
	}
	j := 0
	k := 1
	var c byte
	for idx := range len(str) {
		if str[idx] == '-' {
			continue
		}
		c |= iotivityHexValue(str[idx])
		if (j+1)*2 == k {
			if j == len(id) {
				return uuid.Nil, false
			}
			id[j] = c
			j++
			c = 0
		} else {
			c <<= 4
		}
		k++
	}
	if id == uuid.Nil {
		return uuid.Nil, false
	}
	return id, true
}

// deviceIDReadings returns the device IDs that consumers read from a common name (plgd-dev/device and iotivity-lite
// can read different UUIDs from the same common name).
func deviceIDReadings(commonName string) []string {
	var ids []string
	if id, ok := commonNameUUID(commonName); ok {
		ids = append(ids, id.String())
	}
	if id, ok := iotivityCommonNameUUID(commonName); ok && !slices.Contains(ids, id.String()) {
		ids = append(ids, id.String())
	}
	return ids
}

// DeviceIDFromCommonName returns the device ID (the canonical UUID) of a common name that consumers read as a UUID:
// plgd-dev/device reads uuid:<UUID> case-insensitively, iotivity-lite reads the UUID after the first "uuid:".
func DeviceIDFromCommonName(commonName string) (string, bool) {
	if id, ok := commonNameUUID(commonName); ok {
		return id.String(), true
	}
	if id, ok := iotivityCommonNameUUID(commonName); ok {
		return id.String(), true
	}
	return "", false
}

// validateCommonNameUUID requires a common name that consumers can read as a UUID to be exactly
// uuid:<lowercase UUID with hyphens>, so the hub ID and ownership checks see the same identity as the consumers.
// Consumers differ: plgd-dev/device reads uuid:<UUID> case-insensitively in any form accepted by uuid.Parse,
// iotivity-lite reads the 36 characters after the first "uuid:" anywhere in the common name.
func validateCommonNameUUID(commonName, hubID string) error {
	if id, ok := commonNameUUID(commonName); ok {
		if commonName != "uuid:"+id.String() {
			return fmt.Errorf("common name %v is not in the canonical form uuid:%v", commonName, id.String())
		}
		if strings.EqualFold(id.String(), hubID) {
			return fmt.Errorf("common name contains same value as hub id(%v)", hubID)
		}
		return nil
	}
	if strings.Contains(strings.ToLower(commonName), "uuid:") {
		return fmt.Errorf("common name %v must be in the form uuid:<lowercase UUID with hyphens>", commonName)
	}
	return nil
}

func toSigningRecord(owner, issuerID string, template *x509.Certificate) (*pb.SigningRecord, error) {
	publicKeyRaw, err := x509.MarshalPKIXPublicKey(template.PublicKey)
	if err != nil {
		return nil, err
	}

	publicKey := uuid.NewSHA1(uuid.NameSpaceX500, publicKeyRaw).String()
	id := uuid.NewSHA1(uuid.NameSpaceX500, append([]byte(template.Subject.CommonName), publicKeyRaw...)).String()
	now := time.Now().UnixNano()

	// the device ID is taken only from a canonical uuid:<UUID> common name, the form consumers read as a UUID
	deviceID := ""
	if id, ok := commonNameUUID(template.Subject.CommonName); ok && template.Subject.CommonName == "uuid:"+id.String() {
		deviceID = id.String()
	}

	return &pb.SigningRecord{
		Id:           id,
		Owner:        owner,
		CommonName:   template.Subject.CommonName,
		PublicKey:    publicKey,
		CreationDate: now,
		DeviceId:     deviceID,
		Credential: &pb.CredentialStatus{
			CertificatePem: "",
			Date:           now,
			ValidUntilDate: template.NotAfter.UnixNano(),
			Serial:         template.SerialNumber.String(),
			IssuerId:       issuerID,
		},
	}, nil
}

func (s *CertificateAuthorityServer) getSigningRecord(ctx context.Context, signingRecord *pb.SigningRecord) (*pb.SigningRecord, error) {
	checkForIdentity := signingRecord.GetDeviceId() != "" && signingRecord.GetDeviceId() != signingRecord.GetOwner()
	var err error
	var originalSr *store.SigningRecord
	if checkForIdentity {
		now := time.Now().UnixNano()
		err = s.store.LoadSigningRecords(ctx, signingRecord.GetOwner(), &store.SigningRecordsQuery{
			CommonNameFilter: []string{signingRecord.GetCommonName()},
		}, func(sr *store.SigningRecord) (err error) {
			// _id is calculated as uuid.NewSHA1(uuid.NameSpaceX500, CommonName + PublicKey) -> thus same CommonName and PublicKey == same _id
			if signingRecord.GetPublicKey() != sr.GetPublicKey() &&
				sr.GetCredential().GetValidUntilDate() > now {
				return fmt.Errorf("common name %v with different public key fingerprint exists", sr.GetCommonName())
			}
			if signingRecord.GetId() == sr.GetId() {
				originalSr = sr
			}
			return nil
		})
	} else {
		err = s.store.LoadSigningRecords(ctx, signingRecord.GetOwner(), &store.SigningRecordsQuery{
			IdFilter: []string{signingRecord.GetId()},
		}, func(sr *store.SigningRecord) (err error) {
			originalSr = sr
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	return originalSr, nil
}

func (s *CertificateAuthorityServer) revokeSigningRecord(ctx context.Context, revokedSr *pb.SigningRecord) error {
	revokedCred := revokedSr.GetCredential()
	if revokedCred == nil { // nothing to revoke
		return nil
	}
	query := store.UpdateRevocationListQuery{
		IssuerID: revokedCred.GetIssuerId(),
		RevokedCertificates: []*store.RevocationListCertificate{
			{
				Serial:     revokedCred.GetSerial(),
				ValidUntil: revokedCred.GetValidUntilDate(),
				Revocation: time.Now().UnixNano(),
			},
		},
	}
	_, err := s.store.UpdateRevocationList(ctx, &query)
	return err
}

// checkCommonNameOwnership verifies that the UUID in the common name is not used by another owner.
// The UUID is allowed when it is the owner UUID of the caller. Otherwise it must not be the UUID
// of another owner and it must not be held by an active signing record of another owner.
func (s *CertificateAuthorityServer) checkCommonNameOwnership(ctx context.Context, signingRecord *pb.SigningRecord) error {
	deviceID := signingRecord.GetDeviceId()
	owner := signingRecord.GetOwner()
	if deviceID == "" || deviceID == owner {
		return nil
	}
	if !s.legacyRecords.migrated.Load() {
		// a record stored before the ownership check could be missed
		return errOwnershipNotVerified
	}
	// another representation of the owner UUID of the caller is checked as any other UUID (another owner can use
	// another representation of the UUID)
	errBelongsToAnotherOwner := fmt.Errorf("common name %v belongs to another owner", signingRecord.GetCommonName())
	// the UUID is the owner UUID of another owner which has signing records (the owner UUID is stored as it is in the
	// token, so the representations of the UUID and the stored spellings of it are looked up)
	ownerIDs := ownerUUIDRepresentations(deviceID)
	for _, spelling := range s.legacyRecords.ownerSpellingsOf(deviceID) {
		if !slices.Contains(ownerIDs, spelling) {
			ownerIDs = append(ownerIDs, spelling)
		}
	}
	for _, ownerID := range ownerIDs {
		if ownerID == owner {
			continue
		}
		err := s.store.LoadSigningRecords(ctx, ownerID, &store.SigningRecordsQuery{}, func(*store.SigningRecord) error {
			return errBelongsToAnotherOwner
		})
		if err != nil {
			return ownershipLookupError(err, errBelongsToAnotherOwner)
		}
	}
	// the UUID is read from the common name of an active legacy record of another owner which stores another device ID
	now := time.Now().UnixNano()
	if err := s.checkOtherReadings(ctx, deviceID, owner, now, errBelongsToAnotherOwner); err != nil {
		return ownershipLookupError(err, errBelongsToAnotherOwner)
	}
	// the UUID is used by an active signing record of another owner
	err := s.store.LoadSigningRecords(ctx, "", &store.SigningRecordsQuery{
		DeviceIdFilter: []string{deviceID},
	}, func(sr *store.SigningRecord) error {
		if sr.GetOwner() != owner && sr.GetCredential().GetValidUntilDate() > now {
			return errBelongsToAnotherOwner
		}
		return nil
	})
	return ownershipLookupError(err, errBelongsToAnotherOwner)
}

// ownershipLookupError marks an error of the store during the ownership check, so the client can retry the request
// instead of getting the refusal of the common name.
func ownershipLookupError(err, errBelongs error) error {
	if err == nil || errors.Is(err, errBelongs) {
		return err
	}
	return fmt.Errorf("%w: %w", errOwnershipLookup, err)
}

// checkOtherReadings returns errBelongs if the device ID is read from the common name of an active legacy record of
// another owner which stores another device ID. The record is looked up, so the device ID is released when the record
// is deleted or revoked.
func (s *CertificateAuthorityServer) checkOtherReadings(ctx context.Context, deviceID, owner string, now int64, errBelongs error) error {
	for _, r := range s.legacyRecords.otherReadingsOf(deviceID) {
		if r.owner == owner || r.validUntil <= now {
			continue
		}
		err := s.store.LoadSigningRecords(ctx, r.owner, &store.SigningRecordsQuery{
			IdFilter: []string{r.id},
		}, func(sr *store.SigningRecord) error {
			if sr.GetCredential().GetValidUntilDate() > now {
				return errBelongs
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// updateSigningRecordErrorCode returns the status code of an error of updateSigningRecord: the client can retry
// the request later while the records are migrated.
func updateSigningRecordErrorCode(err error) codes.Code {
	if errors.Is(err, errOwnershipNotVerified) || errors.Is(err, errOwnershipLookup) {
		return codes.Unavailable
	}
	return codes.InvalidArgument
}

func (s *CertificateAuthorityServer) updateSigningRecord(ctx context.Context, signingRecord *pb.SigningRecord) error {
	if err := s.checkCommonNameOwnership(ctx, signingRecord); err != nil {
		return err
	}
	prevSr, err := s.getSigningRecord(ctx, signingRecord)
	if err != nil {
		return err
	}
	if s.store.SupportsRevocationList() && prevSr != nil {
		err = s.revokeSigningRecord(ctx, prevSr)
		if err != nil {
			return fmt.Errorf("failed to revoke original signing record: %w", err)
		}
	}
	// upsert new one
	return s.store.UpdateSigningRecord(ctx, signingRecord)
}

func (s *CertificateAuthorityServer) SignCertificate(ctx context.Context, req *pb.SignCertificateRequest) (*pb.SignCertificateResponse, error) {
	const fmtError = "cannot sign certificate: %v"
	logger := s.logger.With("csr", string(req.GetCertificateSigningRequest()))
	if err := s.validateRequest(req.GetCertificateSigningRequest()); err != nil {
		return nil, logger.LogAndReturnError(status.Errorf(codes.InvalidArgument, fmtError, err))
	}
	signer := s.GetSigner()
	if signer == nil {
		return nil, logger.LogAndReturnError(status.Errorf(codes.InvalidArgument, fmtError, errors.New("signer is empty")))
	}
	cert, signingRecord, err := signer.Sign(ctx, req.GetCertificateSigningRequest())
	if err != nil {
		return nil, logger.LogAndReturnError(status.Errorf(codes.InvalidArgument, fmtError, err))
	}
	credential := signingRecord.GetCredential()
	if credential == nil {
		return nil, logger.LogAndReturnError(status.Errorf(codes.InvalidArgument, fmtError, errors.New("cannot create signing record")))
	}
	credential.CertificatePem = string(cert)
	if err := s.updateSigningRecord(ctx, signingRecord); err != nil {
		return nil, logger.LogAndReturnError(status.Errorf(updateSigningRecordErrorCode(err), fmtError, err))
	}
	logger.With("crt", string(cert)).Debugf("CertificateAuthorityServer.SignCertificate")

	return &pb.SignCertificateResponse{
		Certificate: cert,
	}, nil
}

// ownerUUIDRepresentations returns the representations of the UUID which are kept as owner UUIDs (an owner which is
// a UUID is used as it is in the token): hyphenated, with braces, URN and without hyphens, in lower and upper case.
func ownerUUIDRepresentations(id string) []string {
	lower := strings.ToLower(id)
	compact := strings.ReplaceAll(lower, "-", "")
	forms := []string{lower, "{" + lower + "}", "urn:uuid:" + lower, compact}
	upper := strings.ToUpper(lower)
	out := make([]string, 0, 2*len(forms)+1)
	for _, f := range forms {
		out = append(out, f, strings.ToUpper(f))
	}
	// the URN prefix in lower case with the UUID in upper case
	return append(out, "urn:uuid:"+upper)
}
