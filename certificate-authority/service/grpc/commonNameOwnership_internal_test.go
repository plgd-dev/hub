package grpc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/certificate-authority/pb"
	"github.com/plgd-dev/hub/v2/certificate-authority/store"
	"github.com/plgd-dev/hub/v2/identity-store/events"
	"github.com/plgd-dev/hub/v2/pkg/log"
	pkgGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	pkgX509 "github.com/plgd-dev/hub/v2/pkg/security/x509"
	testX509 "github.com/plgd-dev/hub/v2/test/security/x509"
	"github.com/stretchr/testify/require"
)

// memStore is an in-memory signing records store, it implements only the methods used by signing.
type memStore struct {
	store.Store
	mutex   sync.Mutex
	records map[string]*store.SigningRecord
}

func newMemStore() *memStore {
	return &memStore{records: make(map[string]*store.SigningRecord)}
}

func (s *memStore) BackfillDeviceIDs(_ context.Context, deviceIDFromCommonName func(string) (string, bool)) (int64, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	var count int64
	for _, r := range s.records {
		if r.GetDeviceId() != "" {
			continue
		}
		if id, ok := deviceIDFromCommonName(r.GetCommonName()); ok {
			r.DeviceId = id
			count++
		}
	}
	return count, nil
}

func (s *memStore) LoadOwners(_ context.Context, p func(string) error) error {
	s.mutex.Lock()
	owners := make(map[string]struct{})
	for _, r := range s.records {
		owners[r.GetOwner()] = struct{}{}
	}
	s.mutex.Unlock()
	for owner := range owners {
		if err := p(owner); err != nil {
			return err
		}
	}
	return nil
}

func (s *memStore) LoadUUIDCommonNameRecords(_ context.Context, p store.Process[store.SigningRecord]) error {
	s.mutex.Lock()
	records := make([]*store.SigningRecord, 0, len(s.records))
	now := time.Now().UnixNano()
	for _, r := range s.records {
		if r.GetCredential().GetValidUntilDate() > now && strings.Contains(strings.ToLower(r.GetCommonName()), "uuid:") {
			records = append(records, r)
		}
	}
	s.mutex.Unlock()
	for _, r := range records {
		if err := p(r); err != nil {
			return err
		}
	}
	return nil
}

func (s *memStore) SupportsRevocationList() bool {
	return false
}

func (s *memStore) UpdateSigningRecord(_ context.Context, record *store.SigningRecord) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.records[record.GetId()] = record
	return nil
}

func matchQuery(sr *store.SigningRecord, query *store.SigningRecordsQuery) bool {
	if len(query.GetIdFilter()) == 0 && len(query.GetCommonNameFilter()) == 0 && len(query.GetDeviceIdFilter()) == 0 {
		return true
	}
	for _, id := range query.GetIdFilter() {
		if sr.GetId() == id {
			return true
		}
	}
	for _, cn := range query.GetCommonNameFilter() {
		if sr.GetCommonName() == cn {
			return true
		}
	}
	for _, deviceID := range query.GetDeviceIdFilter() {
		if sr.GetDeviceId() == deviceID {
			return true
		}
	}
	return false
}

func (s *memStore) LoadSigningRecords(_ context.Context, owner string, query *store.SigningRecordsQuery, p store.Process[store.SigningRecord]) error {
	s.mutex.Lock()
	records := make([]*store.SigningRecord, 0, len(s.records))
	for _, sr := range s.records {
		if owner != "" && sr.GetOwner() != owner {
			continue
		}
		if !matchQuery(sr, query) {
			continue
		}
		records = append(records, sr)
	}
	s.mutex.Unlock()
	for _, sr := range records {
		if err := p(sr); err != nil {
			return err
		}
	}
	return nil
}

const testOwnerClaim = "sub"

func newTestCertificateAuthorityServer(t *testing.T, s store.Store, hubID string) *CertificateAuthorityServer {
	rootCert, rootKey := testX509.CreateCACertificate(t)
	certs, err := pkgX509.ParseX509(rootCert)
	require.NoError(t, err)
	signer, err := newSigner(testOwnerClaim, hubID, "", SignerConfig{
		ValidFrom: "now-1h",
		ExpiresIn: time.Hour * 2,
	}, rootKey, certs)
	require.NoError(t, err)
	ca := &CertificateAuthorityServer{
		logger:     log.NewLogger(log.MakeDefaultConfig()),
		ownerClaim: testOwnerClaim,
		store:      s,
		hubID:      hubID,
	}
	ca.signer.Store(signer)
	require.NoError(t, ca.migrateLegacyRecords(context.Background()))
	return ca
}

func ctxWithOwner(t *testing.T, owner string) context.Context {
	token, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		testOwnerClaim: owner,
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	require.NoError(t, err)
	return pkgGrpc.CtxWithIncomingToken(context.Background(), token)
}

type testCSRConfig struct {
	priv       *ecdsa.PrivateKey
	commonName string
	dnsNames   []string
	ips        []net.IP
}

func newTestCSR(t *testing.T, cfg testCSRConfig) []byte {
	priv := cfg.priv
	if priv == nil {
		var err error
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:     pkix.Name{CommonName: cfg.commonName},
		DNSNames:    cfg.dnsNames,
		IPAddresses: cfg.ips,
	}, priv)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

type signFunc func(ca *CertificateAuthorityServer, ctx context.Context, req *pb.SignCertificateRequest) (*pb.SignCertificateResponse, error)

var testSignFuncs = map[string]signFunc{
	"SignCertificate": func(ca *CertificateAuthorityServer, ctx context.Context, req *pb.SignCertificateRequest) (*pb.SignCertificateResponse, error) {
		return ca.SignCertificate(ctx, req)
	},
	"SignIdentityCertificate": func(ca *CertificateAuthorityServer, ctx context.Context, req *pb.SignCertificateRequest) (*pb.SignCertificateResponse, error) {
		return ca.SignIdentityCertificate(ctx, req)
	},
}

// ownershipTest signs certificates by a certificate authority with an in-memory store, each owner uses the same key for
// the same common name.
type ownershipTest struct {
	t    *testing.T
	s    *memStore
	ca   *CertificateAuthorityServer
	fn   signFunc
	keys map[string]*ecdsa.PrivateKey
}

func newOwnershipTest(t *testing.T, fn signFunc) *ownershipTest {
	s := newMemStore()
	return &ownershipTest{
		t:    t,
		s:    s,
		ca:   newTestCertificateAuthorityServer(t, s, uuid.NewString()),
		fn:   fn,
		keys: make(map[string]*ecdsa.PrivateKey),
	}
}

func (o *ownershipTest) key(owner, commonName string) *ecdsa.PrivateKey {
	k, ok := o.keys[owner+"/"+commonName]
	if !ok {
		var err error
		k, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(o.t, err)
		o.keys[owner+"/"+commonName] = k
	}
	return k
}

func (o *ownershipTest) sign(owner, commonName string) error {
	_, err := o.fn(o.ca, ctxWithOwner(o.t, owner), &pb.SignCertificateRequest{
		CertificateSigningRequest: newTestCSR(o.t, testCSRConfig{priv: o.key(owner, commonName), commonName: commonName}),
	})
	return err
}

// expireDevice expires the signing records of the device.
func (o *ownershipTest) expireDevice(deviceID string) {
	for _, sr := range o.s.records {
		if sr.GetDeviceId() == deviceID {
			sr.GetCredential().ValidUntilDate = time.Now().Add(-time.Minute).UnixNano()
		}
	}
}

type ownershipStep struct {
	owner      string
	commonName string
	wantErr    bool
	// stored is a record stored before owners in another form than the canonical UUID were refused
	stored bool
}

// store stores a signing record of the owner as it was stored before the checks.
func (o *ownershipTest) store(owner, commonName string) {
	require.NoError(o.t, o.s.UpdateSigningRecord(context.Background(), &store.SigningRecord{
		Id:         uuid.NewString(),
		Owner:      owner,
		CommonName: commonName,
		Credential: &pb.CredentialStatus{
			ValidUntilDate: time.Now().Add(time.Hour).UnixNano(),
		},
	}))
}

// run signs the setup requests, expires the records of the device and checks
// the results of the steps.
func (o *ownershipTest) run(setup, steps []ownershipStep, expiredDeviceID string) {
	for _, st := range setup {
		if st.stored {
			o.store(st.owner, st.commonName)
			continue
		}
		require.NoError(o.t, o.sign(st.owner, st.commonName))
	}
	o.expireDevice(expiredDeviceID)
	for _, st := range steps {
		err := o.sign(st.owner, st.commonName)
		if st.wantErr {
			require.Error(o.t, err)
			continue
		}
		require.NoError(o.t, err)
	}
}

func TestSignCommonNameOwnership(t *testing.T) {
	const victim = "victim-user"
	const attacker = "attacker-user"
	victimUUID := events.OwnerToUUID(victim)
	attackerUUID := events.OwnerToUUID(attacker)
	upperOwnerUUID := uuid.NewString()
	upperOwner := strings.ToUpper(upperOwnerUUID)
	victimDeviceID := uuid.NewString()
	freeDeviceID := uuid.NewString()
	expiredDeviceID := uuid.NewString()

	type step = ownershipStep
	tests := []struct {
		name  string
		setup []step
		steps []step
	}{
		{
			name: "own owner UUID",
			steps: []step{
				{owner: attacker, commonName: "uuid:" + attackerUUID},
				{owner: attacker, commonName: ""},
			},
		},
		{
			name: "owner UUID of another owner which has signing records",
			setup: []step{
				{owner: victim, commonName: ""},
			},
			steps: []step{
				{owner: attacker, commonName: "uuid:" + victimUUID, wantErr: true},
				{owner: attacker, commonName: "prefix uuid:" + victimUUID, wantErr: true},
				{owner: victim, commonName: "uuid:" + victimUUID},
			},
		},
		{
			name: "owner UUID of another owner with a device signing record only",
			setup: []step{
				{owner: victim, commonName: "uuid:" + victimDeviceID},
			},
			steps: []step{
				{owner: attacker, commonName: "uuid:" + victimUUID, wantErr: true},
			},
		},
		{
			name: "device ID held by another owner",
			setup: []step{
				{owner: victim, commonName: "uuid:" + victimDeviceID},
			},
			steps: []step{
				{owner: attacker, commonName: "uuid:" + victimDeviceID, wantErr: true},
				{owner: victim, commonName: "uuid:" + victimDeviceID},
			},
		},
		{
			name: "device ID not used by another owner",
			steps: []step{
				{owner: attacker, commonName: "uuid:" + freeDeviceID},
				{owner: attacker, commonName: "uuid:" + freeDeviceID},
			},
		},
		{
			name: "owner UUID of the caller held by another owner",
			setup: []step{
				// the record is created before the victim used the certificate authority
				{owner: attacker, commonName: "uuid:" + victimUUID},
			},
			steps: []step{
				{owner: victim, commonName: "uuid:" + victimUUID},
			},
		},
		{
			name: "common name without uuid",
			steps: []step{
				{owner: attacker, commonName: "aa"},
				{owner: victim, commonName: "aa"},
			},
		},
		{
			name: "owner UUID of another owner stored in upper case",
			setup: []step{
				{owner: upperOwner, commonName: "uuid:" + upperOwner, stored: true},
			},
			steps: []step{
				{owner: attacker, commonName: "uuid:" + upperOwnerUUID, wantErr: true},
			},
		},
		{
			name: "owner UUID in another form than the canonical one",
			steps: []step{
				{owner: upperOwner, commonName: "uuid:" + upperOwnerUUID, wantErr: true},
				{owner: upperOwner, commonName: "", wantErr: true},
				{owner: "{" + upperOwnerUUID + "}", commonName: "", wantErr: true},
				{owner: upperOwnerUUID, commonName: ""},
			},
		},
		{
			name: "owner UUID of another owner claimed by another representation",
			setup: []step{
				{owner: victimUUID, commonName: ""},
			},
			steps: []step{
				{owner: "{" + victimUUID + "}", commonName: "uuid:" + victimUUID, wantErr: true},
				{owner: strings.ToUpper(victimUUID), commonName: "uuid:" + victimUUID, wantErr: true},
				{owner: "urn:uuid:" + victimUUID, commonName: "uuid:" + victimUUID, wantErr: true},
			},
		},
		{
			name: "expired device record of another owner",
			setup: []step{
				{owner: victim, commonName: "uuid:" + expiredDeviceID},
			},
			steps: []step{
				{owner: attacker, commonName: "uuid:" + expiredDeviceID},
			},
		},
	}

	for _, tt := range tests {
		for fnName, fn := range testSignFuncs {
			t.Run(tt.name+"/"+fnName, func(t *testing.T) {
				newOwnershipTest(t, fn).run(tt.setup, tt.steps, expiredDeviceID)
			})
		}
	}
}

func TestSignDropsSubjectAlternativeNames(t *testing.T) {
	for fnName, fn := range testSignFuncs {
		t.Run(fnName, func(t *testing.T) {
			ca := newTestCertificateAuthorityServer(t, newMemStore(), uuid.NewString())
			resp, err := fn(ca, ctxWithOwner(t, "owner"), &pb.SignCertificateRequest{
				CertificateSigningRequest: newTestCSR(t, testCSRConfig{
					commonName: "uuid:" + uuid.NewString(),
					dnsNames:   []string{"coap-gateway.example.com"},
					ips:        []net.IP{net.ParseIP("10.0.0.1")},
				}),
			})
			require.NoError(t, err)
			certs, err := pkgX509.ParseX509(resp.GetCertificate())
			require.NoError(t, err)
			require.NotEmpty(t, certs)
			require.Empty(t, certs[0].DNSNames)
			require.Empty(t, certs[0].IPAddresses)
			require.False(t, certs[0].IsCA)
		})
	}
}

func TestValidateCommonNameUUID(t *testing.T) {
	const hubID = "6a9b5a66-6a2f-4b0e-9d6b-d1f7b9a1a7e1"
	const deviceID = "9d017fad-2961-4fcc-94a9-1e1291a88ffc"
	tests := []struct {
		name       string
		commonName string
		wantErr    bool
	}{
		{name: "canonical", commonName: "uuid:" + deviceID},
		{name: "not a uuid common name", commonName: "hub-service"},
		{name: "other prefix", commonName: "id:" + strings.ToUpper(deviceID)},
		{name: "uppercase uuid", commonName: "uuid:" + strings.ToUpper(deviceID), wantErr: true},
		{name: "uppercase prefix", commonName: "UUID:" + deviceID, wantErr: true},
		{name: "without hyphens", commonName: "uuid:" + strings.ReplaceAll(deviceID, "-", ""), wantErr: true},
		{name: "braces", commonName: "uuid:{" + deviceID + "}", wantErr: true},
		{name: "urn form", commonName: "uuid:urn:uuid:" + deviceID, wantErr: true},
		{name: "uuid after a prefix", commonName: "prefix uuid:" + deviceID, wantErr: true},
		{name: "uuid with a suffix", commonName: "uuid:" + deviceID + " suffix", wantErr: true},
		{name: "owner UUID without prefix", commonName: deviceID},
		{name: "hub id", commonName: "uuid:" + hubID, wantErr: true},
		{name: "hub id configured in uppercase", commonName: "uuid:" + hubID, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := hubID
			if tt.name == "hub id configured in uppercase" {
				hub = strings.ToUpper(hubID)
			}
			err := validateCommonNameUUID(tt.commonName, hub)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestLegacyRecordWithoutDeviceIDBackfilled(t *testing.T) {
	for name, fn := range testSignFuncs {
		t.Run(name, func(t *testing.T) {
			o := newOwnershipTest(t, fn)
			deviceID := uuid.NewString()
			// an active record of another owner stored without the device ID (its common name was not taken as the
			// device ID)
			legacyCN := "UUID:" + strings.ToUpper(deviceID)
			o.s.records["legacy"] = &store.SigningRecord{
				Id:         "legacy",
				Owner:      "owner-1",
				CommonName: legacyCN,
				Credential: &pb.CredentialStatus{
					ValidUntilDate: time.Now().Add(time.Hour).UnixNano(),
				},
			}
			n, err := o.s.BackfillDeviceIDs(context.Background(), DeviceIDFromCommonName)
			require.NoError(t, err)
			require.Equal(t, int64(1), n)
			require.Equal(t, deviceID, o.s.records["legacy"].GetDeviceId())
			// the device belongs to the owner of the record
			require.Error(t, o.sign("owner-2", "uuid:"+deviceID))
			// a record which is not a device is not changed
			o.s.records["other"] = &store.SigningRecord{Id: "other", Owner: "owner-1", CommonName: "uuid:not-a-uuid"}
			n, err = o.s.BackfillDeviceIDs(context.Background(), DeviceIDFromCommonName)
			require.NoError(t, err)
			require.Equal(t, int64(0), n)
			require.Empty(t, o.s.records["other"].GetDeviceId())
		})
	}
}
