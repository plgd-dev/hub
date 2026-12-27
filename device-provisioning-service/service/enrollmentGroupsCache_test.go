package service_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"os"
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
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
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
	peer := &service.VerifiedPeer{
		Chains:   [][]*x509.Certificate{{newDeviceCert(t)}},
		GroupIDs: []string{allowed.GetId()},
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
	altRoots, err := security.LoadX509(os.Getenv("TEST_DPS_ROOT_CA_CERT_ALT"))
	require.NoError(t, err)
	require.NotEmpty(t, altRoots)
	// a group of another owner with a lead certificate name of a presented certificate (e.g. a cross-signed
	// intermediate certificate), its attestation certificate chain is a file that is not allowed, so it verified no chain
	notAllowed := test.NewEnrollmentGroup(t, uuid.NewString(), "anotherOwner")
	notAllowed.GetAttestationMechanism().GetX509().CertificateChain = os.Getenv("TEST_DPS_ROOT_CA_CERT_ALT")
	notAllowed.GetAttestationMechanism().GetX509().LeadCertificateName = altRoots[0].Subject.CommonName
	require.NoError(t, store.CreateEnrollmentGroup(ctx, notAllowed.GetOwner(), notAllowed))

	device := newDeviceCert(t)
	egCache := service.NewEnrollmentGroupsCache(ctx, time.Minute, store, service.FileReferenceAllowlist{}, log.Get())
	defer egCache.Close()

	// the group is not a candidate of the verified chain
	peer := &service.VerifiedPeer{
		Chains:      [][]*x509.Certificate{{device}},
		GroupIDs:    []string{allowed.GetId()},
		IssuerNames: []string{device.Issuer.CommonName},
	}
	g, ok, err := egCache.GetEnrollmentGroup(ctx, peer)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, allowed.GetId(), g.GetId())

	// the group is a candidate of a presented certificate
	peer.IssuerNames = append(peer.IssuerNames, altRoots[0].Subject.CommonName)
	_, ok, err = egCache.GetEnrollmentGroup(ctx, peer)
	require.Error(t, err)
	require.False(t, ok)
}
