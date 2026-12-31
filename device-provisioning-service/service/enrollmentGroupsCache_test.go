package service_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/device-provisioning-service/service"
	"github.com/plgd-dev/hub/v2/device-provisioning-service/test"
	"github.com/plgd-dev/hub/v2/pkg/log"
	"github.com/plgd-dev/kit/v2/security"
	"github.com/stretchr/testify/require"
)

// newDeviceCert returns a device certificate signed by the intermediate CA of the tests
func newDeviceCert(t *testing.T) *x509.Certificate {
	return newDeviceCertWithValidity(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
}

func newDeviceCertWithValidity(t *testing.T, notBefore, notAfter time.Time) *x509.Certificate {
	signerCerts, err := security.LoadX509(os.Getenv("TEST_DPS_INTERMEDIATE_CA_CERT"))
	require.NoError(t, err)
	require.NotEmpty(t, signerCerts)
	signerKey, err := security.LoadX509PrivateKey(os.Getenv("TEST_DPS_INTERMEDIATE_CA_KEY"))
	require.NoError(t, err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "uuid:" + uuid.NewString()},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	raw, err := x509.CreateCertificate(rand.Reader, template, signerCerts[0], &key.PublicKey, signerKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(raw)
	require.NoError(t, err)
	return cert
}

func TestGetEnrollmentGroupCandidateNotLoaded(t *testing.T) {
	store, tearDown := test.NewMongoStore(t)
	defer tearDown()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*20)
	defer cancel()

	allowed := test.NewEnrollmentGroup(t, uuid.NewString(), test.DPSOwner)
	require.NoError(t, store.CreateEnrollmentGroup(ctx, allowed.GetOwner(), allowed))
	device := newDeviceCert(t)
	peer := &service.VerifiedPeer{
		Chains:       [][]*x509.Certificate{{device}},
		GroupIDs:     []string{allowed.GetId()},
		Certificates: []*x509.Certificate{device},
	}
	egCache := service.NewEnrollmentGroupsCache(ctx, time.Minute, store, service.FileReferenceAllowlist{}, log.Get())
	defer egCache.Close()

	g, ok, err := egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, allowed.GetId(), g.GetId())

	// a candidate group of another owner with an attestation certificate chain file that is not allowed: it cannot be
	// compared with the chains, so the allowed group is not selected instead of it
	notAllowed := test.NewEnrollmentGroup(t, uuid.NewString(), "anotherOwner")
	notAllowed.GetAttestationMechanism().GetX509().CertificateChain = os.Getenv("TEST_DPS_INTERMEDIATE_CA_CERT")
	require.NoError(t, store.CreateEnrollmentGroup(ctx, notAllowed.GetOwner(), notAllowed))
	_, ok, err = egCache.GetEnrollmentGroup(ctx, peer)
	require.Error(t, err)
	require.False(t, ok)
}

func TestGetEnrollmentGroupPresentedCandidateNotLoaded(t *testing.T) {
	store, tearDown := test.NewMongoStore(t)
	defer tearDown()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*20)
	defer cancel()

	allowed := test.NewEnrollmentGroup(t, uuid.NewString(), test.DPSOwner)
	require.NoError(t, store.CreateEnrollmentGroup(ctx, allowed.GetOwner(), allowed))
	// a group of another owner with a lead certificate name of a presented certificate which is not in the verified
	// chains (e.g. the issuer of a cross-signed intermediate certificate), its attestation certificate chain is a file
	// that is not allowed, so it verified no chain
	presentedIssuer := newTestCA(t, "presented-"+uuid.NewString(), nil)
	presentedIssuerName := presentedIssuer.cert.Subject.CommonName
	chainFile := filepath.Join(t.TempDir(), "presented.pem")
	require.NoError(t, os.WriteFile(chainFile, presentedIssuer.pem, 0o600))
	notAllowed := test.NewEnrollmentGroup(t, uuid.NewString(), "anotherOwner")
	notAllowed.GetAttestationMechanism().GetX509().CertificateChain = chainFile
	notAllowed.GetAttestationMechanism().GetX509().LeadCertificateName = presentedIssuerName
	require.NoError(t, store.CreateEnrollmentGroup(ctx, notAllowed.GetOwner(), notAllowed))

	device := newDeviceCert(t)
	egCache := service.NewEnrollmentGroupsCache(ctx, time.Minute, store, service.FileReferenceAllowlist{}, log.Get())
	defer egCache.Close()

	// the group is not a candidate of the verified chain
	peer := &service.VerifiedPeer{
		Chains:       [][]*x509.Certificate{{device}},
		GroupIDs:     []string{allowed.GetId()},
		Certificates: []*x509.Certificate{device},
		IssuerNames:  []string{device.Issuer.CommonName},
	}
	g, ok, err := egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, allowed.GetId(), g.GetId())

	// the group is a candidate of a presented certificate
	peer.IssuerNames = append(peer.IssuerNames, presentedIssuerName)
	_, ok, err = egCache.GetEnrollmentGroup(ctx, peer)
	require.Error(t, err)
	require.False(t, ok)
}

func TestGetEnrollmentGroupChangedAfterVerification(t *testing.T) {
	store, tearDown := test.NewMongoStore(t)
	defer tearDown()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*20)
	defer cancel()

	group := test.NewEnrollmentGroup(t, uuid.NewString(), test.DPSOwner)
	require.NoError(t, store.CreateEnrollmentGroup(ctx, group.GetOwner(), group))
	device := newDeviceCert(t)
	peer := &service.VerifiedPeer{
		Chains:       [][]*x509.Certificate{{device}},
		GroupIDs:     []string{group.GetId()},
		Certificates: []*x509.Certificate{device},
	}
	egCache := service.NewEnrollmentGroupsCache(ctx, time.Minute, store, service.FileReferenceAllowlist{}, log.Get())
	defer egCache.Close()

	g, ok, err := egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, group.GetId(), g.GetId())

	// a peer without the presented certificates is not verified by any group
	_, ok, err = egCache.GetEnrollmentGroup(ctx, &service.VerifiedPeer{
		Chains:   peer.Chains,
		GroupIDs: peer.GroupIDs,
	})
	require.NoError(t, err)
	require.False(t, ok)

	// the trust configuration of the group is changed after the verification of the device: the group does not
	// verify the device anymore, so it is not selected with the result of the verification
	// the midpoint of the validity is in the validity of the intermediate CA (it is generated for the tests)
	signerCerts, err := security.LoadX509(os.Getenv("TEST_DPS_INTERMEDIATE_CA_CERT"))
	require.NoError(t, err)
	require.NotEmpty(t, signerCerts)
	expired := newDeviceCertWithValidity(t, signerCerts[0].NotBefore, time.Now().Add(-time.Second))
	group.GetAttestationMechanism().GetX509().ExpiredCertificateEnabled = true
	require.NoError(t, store.UpdateEnrollmentGroup(ctx, group.GetOwner(), group))
	peer = &service.VerifiedPeer{
		Chains:       [][]*x509.Certificate{{expired}},
		GroupIDs:     []string{group.GetId()},
		Certificates: []*x509.Certificate{expired},
	}
	g, ok, err = egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, group.GetId(), g.GetId())
	group.GetAttestationMechanism().GetX509().ExpiredCertificateEnabled = false
	require.NoError(t, store.UpdateEnrollmentGroup(ctx, group.GetOwner(), group))
	_, ok, err = egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestGetEnrollmentGroupAddedAfterVerification(t *testing.T) {
	store, tearDown := test.NewMongoStore(t)
	defer tearDown()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*20)
	defer cancel()

	// the added group has the lower ID, so it is preferred among equally specific groups
	ids := []string{uuid.NewString(), uuid.NewString()}
	slices.Sort(ids)
	verifiedGroup := test.NewEnrollmentGroup(t, ids[1], test.DPSOwner)
	require.NoError(t, store.CreateEnrollmentGroup(ctx, verifiedGroup.GetOwner(), verifiedGroup))
	device := newDeviceCert(t)
	peer := &service.VerifiedPeer{
		Chains:       [][]*x509.Certificate{{device}},
		GroupIDs:     []string{verifiedGroup.GetId()},
		Certificates: []*x509.Certificate{device},
	}
	egCache := service.NewEnrollmentGroupsCache(ctx, time.Minute, store, service.FileReferenceAllowlist{}, log.Get())
	defer egCache.Close()

	// a group of the owner added after the verification of the device that is preferred by the selection (equally
	// specific with a lower ID) is selected
	addedGroup := test.NewEnrollmentGroup(t, ids[0], test.DPSOwner)
	require.NoError(t, store.CreateEnrollmentGroup(ctx, addedGroup.GetOwner(), addedGroup))
	g, ok, err := egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, addedGroup.GetId(), g.GetId())
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, commonName string, issuer *testCA) testCA {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	parent, parentKey := tmpl, key
	if issuer != nil {
		parent, parentKey = issuer.cert, issuer.key
	}
	raw, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(raw)
	require.NoError(t, err)
	return testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})}
}

func TestGetEnrollmentGroupCandidateOfVerifiedIssuer(t *testing.T) {
	store, tearDown := test.NewMongoStore(t)
	defer tearDown()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*20)
	defer cancel()

	root := newTestCA(t, "root-"+uuid.NewString(), nil)
	intermediate := newTestCA(t, "intermediate-"+uuid.NewString(), &root)
	deviceKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	raw, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "uuid:" + uuid.NewString()},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, intermediate.cert, &deviceKey.PublicKey, intermediate.key)
	require.NoError(t, err)
	device, err := x509.ParseCertificate(raw)
	require.NoError(t, err)
	dataURI := func(data []byte) string {
		return "data:;base64," + base64.StdEncoding.EncodeToString(data)
	}

	// the group verifies the device by its chain up to the root
	byIntermediate := test.NewEnrollmentGroup(t, uuid.NewString(), test.DPSOwner)
	byIntermediate.GetAttestationMechanism().GetX509().CertificateChain = dataURI(append(append([]byte{}, intermediate.pem...), root.pem...))
	byIntermediate.GetAttestationMechanism().GetX509().LeadCertificateName = intermediate.cert.Subject.CommonName
	require.NoError(t, store.CreateEnrollmentGroup(ctx, byIntermediate.GetOwner(), byIntermediate))

	peer := &service.VerifiedPeer{
		Chains:       [][]*x509.Certificate{{device}},
		GroupIDs:     []string{byIntermediate.GetId()},
		Certificates: []*x509.Certificate{device},
		IssuerNames:  []string{device.Issuer.CommonName},
	}
	egCache := service.NewEnrollmentGroupsCache(ctx, time.Minute, store, service.FileReferenceAllowlist{}, log.Get())
	defer egCache.Close()
	g, ok, err := egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, byIntermediate.GetId(), g.GetId())

	// a group of another owner for the root, which is found only by the verification: the conflict is detected
	byRoot := test.NewEnrollmentGroup(t, uuid.NewString(), "anotherOwner")
	byRoot.GetAttestationMechanism().GetX509().CertificateChain = dataURI(root.pem)
	byRoot.GetAttestationMechanism().GetX509().LeadCertificateName = root.cert.Subject.CommonName
	require.NoError(t, store.CreateEnrollmentGroup(ctx, byRoot.GetOwner(), byRoot))
	_, ok, err = egCache.GetEnrollmentGroup(ctx, peer)
	require.ErrorContains(t, err, "several owners")
	require.False(t, ok)
}
