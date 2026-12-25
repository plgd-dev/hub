package service

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"

	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
	"github.com/stretchr/testify/require"
)

type testCert struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCert(t *testing.T, commonName string, isCA bool, issuer *testCert) testCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	if isCA {
		tmpl.IsCA = true
		tmpl.BasicConstraintsValid = true
		tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature
		tmpl.ExtKeyUsage = nil
	}
	parent, parentKey := tmpl, key
	if issuer != nil {
		parent, parentKey = issuer.cert, issuer.key
	}
	raw, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(raw)
	require.NoError(t, err)
	return testCert{cert: cert, key: key}
}

func newTestEnrollmentGroup(id, owner string, ca *x509.Certificate) *EnrollmentGroup {
	return &EnrollmentGroup{
		EnrollmentGroup: &pb.EnrollmentGroup{
			Id:    id,
			Owner: owner,
			AttestationMechanism: &pb.AttestationMechanism{
				X509: &pb.X509Configuration{
					LeadCertificateName: ca.Subject.CommonName,
				},
			},
		},
		AttestationMechanismX509CertificateChain: []*x509.Certificate{ca},
	}
}

func TestSelectEnrollmentGroup(t *testing.T) {
	root := newTestCert(t, "root", true, nil)
	intermediate := newTestCert(t, "intermediate", true, &root)
	device := newTestCert(t, "device", false, &intermediate)
	otherRoot := newTestCert(t, "otherRoot", true, nil)
	otherDevice := newTestCert(t, "otherDevice", false, &otherRoot)
	chain := [][]*x509.Certificate{{device.cert, intermediate.cert, root.cert}}

	victimIntermediate := newTestEnrollmentGroup("b-victim-intermediate", "victim", intermediate.cert)
	victimIntermediate2 := newTestEnrollmentGroup("a-victim-intermediate", "victim", intermediate.cert)
	victimRoot := newTestEnrollmentGroup("c-victim-root", "victim", root.cert)
	attackerIntermediate := newTestEnrollmentGroup("0-attacker-intermediate", "attacker", intermediate.cert)
	attackerRoot := newTestEnrollmentGroup("0-attacker-root", "attacker", root.cert)
	other := newTestEnrollmentGroup("other", "other", otherRoot.cert)

	tests := []struct {
		name    string
		chains  [][]*x509.Certificate
		groups  []*EnrollmentGroup
		wantID  string
		wantErr bool
	}{
		{
			name:   "no group",
			chains: chain,
			groups: []*EnrollmentGroup{other},
		},
		{
			name:   "single group",
			chains: chain,
			groups: []*EnrollmentGroup{other, victimIntermediate},
			wantID: victimIntermediate.GetId(),
		},
		{
			name:   "most specific group of one owner",
			chains: chain,
			groups: []*EnrollmentGroup{victimRoot, victimIntermediate},
			wantID: victimIntermediate.GetId(),
		},
		{
			name:   "lowest ID among equal groups of one owner",
			chains: chain,
			groups: []*EnrollmentGroup{victimIntermediate, victimIntermediate2},
			wantID: victimIntermediate2.GetId(),
		},
		{
			name:    "same CA registered by another owner",
			chains:  chain,
			groups:  []*EnrollmentGroup{victimIntermediate, attackerIntermediate},
			wantErr: true,
		},
		{
			name:    "another owner registered a more specific CA",
			chains:  chain,
			groups:  []*EnrollmentGroup{victimRoot, attackerIntermediate},
			wantErr: true,
		},
		{
			name:    "another owner registered a less specific CA",
			chains:  chain,
			groups:  []*EnrollmentGroup{attackerRoot, victimIntermediate},
			wantErr: true,
		},
		{
			name:   "groups of other owners for other CAs do not conflict",
			chains: [][]*x509.Certificate{{otherDevice.cert, otherRoot.cert}},
			groups: []*EnrollmentGroup{victimIntermediate, attackerRoot, other},
			wantID: other.GetId(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for range 10 {
				got, ok, err := selectEnrollmentGroup(tt.chains, tt.groups)
				if tt.wantErr {
					require.Error(t, err)
					require.False(t, ok)
					require.Nil(t, got)
					return
				}
				require.NoError(t, err)
				if tt.wantID == "" {
					require.False(t, ok)
					require.Nil(t, got)
					return
				}
				require.True(t, ok)
				require.Equal(t, tt.wantID, got.GetId())
			}
		})
	}
}

func TestIssuerNamesOfChains(t *testing.T) {
	root := newTestCert(t, "root", true, nil)
	intermediate := newTestCert(t, "intermediate", true, &root)
	device := newTestCert(t, "device", false, &intermediate)
	got := issuerNamesOfChains([][]*x509.Certificate{
		{device.cert, intermediate.cert, root.cert},
		{device.cert, intermediate.cert},
	})
	require.Equal(t, []string{"intermediate", "root"}, got)
	require.Empty(t, issuerNamesOfChains(nil))
}
