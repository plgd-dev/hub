package service

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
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

func groupIDs(groups []*EnrollmentGroup) []string {
	ids := make([]string, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.GetId())
	}
	return ids
}

func TestSelectEnrollmentGroupOnlyVerified(t *testing.T) {
	root := newTestCert(t, "root", true, nil)
	intermediate := newTestCert(t, "intermediate", true, &root)
	device := newTestCert(t, "device", false, &intermediate)
	chains := [][]*x509.Certificate{{device.cert, intermediate.cert, root.cert}}
	byRoot := newTestEnrollmentGroup("b-root", "owner", root.cert)
	byIntermediate := newTestEnrollmentGroup("a-intermediate", "owner", intermediate.cert)
	groups := []*EnrollmentGroup{byRoot, byIntermediate}

	// only the group of the root verified the device certificate (e.g. an expired certificate is enabled only by it)
	got, ok, err := selectEnrollmentGroup(chains, nil, groups, []string{byRoot.GetId()})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, byRoot.GetId(), got.GetId())

	// no group verified the device certificate
	got, ok, err = selectEnrollmentGroup(chains, nil, groups, nil)
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, got)

	// a matching group of another owner is a conflict even if it did not verify the device certificate
	other := newTestEnrollmentGroup("c-other", "other", intermediate.cert)
	_, ok, err = selectEnrollmentGroup(chains, nil, []*EnrollmentGroup{byRoot, other}, []string{byRoot.GetId()})
	require.Error(t, err)
	require.False(t, ok)
}

func TestSelectEnrollmentGroupFileReferenceNotAllowed(t *testing.T) {
	root := newTestCert(t, "root", true, nil)
	intermediate := newTestCert(t, "intermediate", true, &root)
	device := newTestCert(t, "device", false, &intermediate)
	chains := [][]*x509.Certificate{{device.cert, intermediate.cert, root.cert}}
	byRoot := newTestEnrollmentGroup("a-root", "owner", root.cert)
	byIntermediate := newTestEnrollmentGroup("b-intermediate", "owner", intermediate.cert)
	byIntermediate.fileReferenceErr = errors.New("preSharedKey - file paths are supported only for records from the configuration file")
	verified := []string{byRoot.GetId(), byIntermediate.GetId()}

	// the most specific group has a file reference that is not allowed, the less specific group is not used
	got, ok, err := selectEnrollmentGroup(chains, nil, []*EnrollmentGroup{byRoot, byIntermediate}, verified)
	require.Error(t, err)
	require.False(t, ok)
	require.Nil(t, got)

	// a less specific group with a file reference that is not allowed does not prevent the selection
	byRoot.fileReferenceErr = byIntermediate.fileReferenceErr
	byIntermediate.fileReferenceErr = nil
	got, ok, err = selectEnrollmentGroup(chains, nil, []*EnrollmentGroup{byRoot, byIntermediate}, verified)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, byIntermediate.GetId(), got.GetId())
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
				got, ok, err := selectEnrollmentGroup(tt.chains, nil, tt.groups, groupIDs(tt.groups))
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

// crossCertificate issues a certificate for the subject and the key of the certificate by another issuer.
func crossCertificate(t *testing.T, c, issuer testCert) *x509.Certificate {
	t.Helper()
	tmpl := *c.cert
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	require.NoError(t, err)
	tmpl.SerialNumber = serial
	raw, err := x509.CreateCertificate(rand.Reader, &tmpl, issuer.cert, &c.key.PublicKey, issuer.key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(raw)
	require.NoError(t, err)
	return cert
}

func TestSelectEnrollmentGroupOverAllChains(t *testing.T) {
	root := newTestCert(t, "root", true, nil)
	otherRoot := newTestCert(t, "otherRoot", true, nil)
	intermediate := newTestCert(t, "intermediate", true, &root)
	device := newTestCert(t, "device", false, &intermediate)
	// the intermediate CA is cross-certified by another root: the device has two verified chains
	crossIntermediate := crossCertificate(t, intermediate, otherRoot)
	chain1 := []*x509.Certificate{device.cert, intermediate.cert, root.cert}
	chain2 := []*x509.Certificate{device.cert, crossIntermediate, otherRoot.cert}

	byRoot := newTestEnrollmentGroup("b-root", "owner", root.cert)
	byOtherRoot := newTestEnrollmentGroup("a-other-root", "owner", otherRoot.cert)
	byIntermediate := newTestEnrollmentGroup("c-intermediate", "owner", intermediate.cert)
	otherOwner := newTestEnrollmentGroup("d-other-owner", "other", otherRoot.cert)
	groups := []*EnrollmentGroup{byRoot, byOtherRoot}

	// equally specific groups of one owner in different chains: the lowest ID regardless of the order of chains
	for _, chains := range [][][]*x509.Certificate{{chain1, chain2}, {chain2, chain1}} {
		got, ok, err := selectEnrollmentGroup(chains, nil, groups, groupIDs(groups))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, byOtherRoot.GetId(), got.GetId())

		// the most specific group in any chain
		got, ok, err = selectEnrollmentGroup(chains, nil, append([]*EnrollmentGroup{byIntermediate}, groups...), groupIDs(append([]*EnrollmentGroup{byIntermediate}, groups...)))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, byIntermediate.GetId(), got.GetId())

		// a group of another owner in another chain is a conflict
		_, ok, err = selectEnrollmentGroup(chains, nil, []*EnrollmentGroup{byRoot, otherOwner}, groupIDs([]*EnrollmentGroup{byRoot, otherOwner}))
		require.Error(t, err)
		require.False(t, ok)
	}
	// a presented certificate that is not in the verified chain matches a group of another owner: a conflict, the
	// group is not selected
	presented := []*x509.Certificate{device.cert, intermediate.cert, crossIntermediate}
	_, ok, err := selectEnrollmentGroup([][]*x509.Certificate{chain1}, nil, []*EnrollmentGroup{byRoot, otherOwner}, groupIDs([]*EnrollmentGroup{byRoot, otherOwner}))
	require.NoError(t, err)
	require.True(t, ok)
	_, ok, err = selectEnrollmentGroup([][]*x509.Certificate{chain1}, presented, []*EnrollmentGroup{byRoot, otherOwner}, []string{byRoot.GetId(), otherOwner.GetId()})
	require.Error(t, err)
	require.False(t, ok)
	// a presented certificate of the same owner is not selected (it is not in a verified chain)
	got, ok, err := selectEnrollmentGroup([][]*x509.Certificate{chain1}, presented, []*EnrollmentGroup{byRoot, byOtherRoot}, groupIDs([]*EnrollmentGroup{byRoot, byOtherRoot}))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, byRoot.GetId(), got.GetId())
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

func TestCandidateGroupsAddChanged(t *testing.T) {
	ca := newTestCert(t, "ca", true, nil)
	otherCA := newTestCert(t, "ca", true, nil)
	device := newTestCert(t, "device", false, &ca)
	certificates := []*x509.Certificate{device.cert}

	var cands candidateGroups
	require.NoError(t, cands.add(certificates, []*EnrollmentGroup{newTestEnrollmentGroup("group", "owner", ca.cert)}))
	// the same group loaded again
	require.NoError(t, cands.add(certificates, []*EnrollmentGroup{newTestEnrollmentGroup("group", "owner", ca.cert)}))
	// the file of the attestation certificate chain was changed, its reference is the same
	err := cands.add(certificates, []*EnrollmentGroup{newTestEnrollmentGroup("group", "owner", otherCA.cert)})
	require.ErrorIs(t, err, errEnrollmentGroupNotUsable)
}
