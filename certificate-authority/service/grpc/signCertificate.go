package grpc

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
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

// DeviceIDFromCommonName returns the device ID (the canonical UUID) of a common name that consumers read as a UUID.
func DeviceIDFromCommonName(commonName string) (string, bool) {
	id, ok := commonNameUUID(commonName)
	if !ok {
		return "", false
	}
	return id.String(), true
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
	// another representation of the owner UUID of the caller is checked as any other UUID (another owner can use
	// another representation of the UUID)
	errBelongsToAnotherOwner := fmt.Errorf("common name %v belongs to another owner", signingRecord.GetCommonName())
	// the UUID is the owner UUID of another owner which has signing records (the owner UUID is stored as it is in the
	// token, so the representations of the UUID are looked up)
	for _, ownerID := range ownerUUIDRepresentations(deviceID) {
		if ownerID == owner {
			continue
		}
		err := s.store.LoadSigningRecords(ctx, ownerID, &store.SigningRecordsQuery{}, func(*store.SigningRecord) error {
			return errBelongsToAnotherOwner
		})
		if err != nil {
			return err
		}
	}
	// the UUID is used by an active signing record of another owner
	now := time.Now().UnixNano()
	return s.store.LoadSigningRecords(ctx, "", &store.SigningRecordsQuery{
		DeviceIdFilter: []string{deviceID},
	}, func(sr *store.SigningRecord) error {
		if sr.GetOwner() != owner && sr.GetCredential().GetValidUntilDate() > now {
			return errBelongsToAnotherOwner
		}
		return nil
	})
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
		return nil, logger.LogAndReturnError(status.Errorf(codes.InvalidArgument, fmtError, err))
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
