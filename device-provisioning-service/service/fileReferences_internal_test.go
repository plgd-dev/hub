package service

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
	"github.com/plgd-dev/hub/v2/pkg/config/property/urischeme"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestFileReferenceAllowlist(t *testing.T) {
	dir := t.TempDir()
	root := newTestCert(t, "root", true, nil)
	chainFile := filepath.Join(dir, "chain.pem")
	require.NoError(t, os.WriteFile(chainFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.cert.Raw}), 0o600))
	pskFile := filepath.Join(dir, "psk")
	require.NoError(t, os.WriteFile(pskFile, []byte("0123456789abcdef"), 0o600))
	secretFile := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(secretFile, []byte("secret"), 0o600))
	otherFile := filepath.Join(dir, "other")
	require.NoError(t, os.WriteFile(otherFile, []byte("0123456789abcdef"), 0o600))

	hubCfg := HubConfig{
		ID:       uuid.NewString(),
		Gateways: []string{"coaps+tcp://127.0.0.1:5684"},
	}
	hubCfg.CertificateAuthority.Connection.Addr = "127.0.0.1:1234"
	hubCfg.CertificateAuthority.Connection.TLS.UseSystemCAPool = true
	hubCfg.Authorization.OwnerClaim = "sub"
	hubCfg.Authorization.Provider.Name = "plgd"
	hubCfg.Authorization.Provider.Authority = "https://127.0.0.1"
	hubCfg.Authorization.Provider.ClientID = "clientID"
	hubCfg.Authorization.Provider.ClientSecretFile = urischeme.URIScheme(secretFile)
	hubCfg.Authorization.Provider.HTTP.TLS.UseSystemCAPool = true

	egCfg := EnrollmentGroupConfig{
		ID:               uuid.NewString(),
		Owner:            "owner",
		Hubs:             []HubConfig{hubCfg},
		PreSharedKeyFile: urischeme.URIScheme(pskFile),
	}
	egCfg.AttestationMechanism.X509.CertificateChain = urischeme.URIScheme(chainFile)
	eg, hubs, err := egCfg.ToProto()
	require.NoError(t, err)
	require.Len(t, hubs, 1)
	hub := hubs[0]

	a, err := NewFileReferenceAllowlist(EnrollmentGroups{egCfg})
	require.NoError(t, err)

	// records from the configuration file
	require.NoError(t, a.CheckEnrollmentGroup(eg))
	require.NoError(t, a.CheckHub(hub))

	// records with inline data only
	require.NoError(t, a.CheckEnrollmentGroup(&pb.EnrollmentGroup{Id: uuid.NewString(), Owner: "owner"}))

	// another file of the pre-shared key: only the attestation certificate chain is allowed
	pskEg := proto.Clone(eg).(*pb.EnrollmentGroup)
	pskEg.PreSharedKey = otherFile
	require.Error(t, a.CheckEnrollmentGroup(pskEg))
	require.NoError(t, a.CheckEnrollmentGroupAttestation(pskEg))
	chainEg := proto.Clone(eg).(*pb.EnrollmentGroup)
	chainEg.GetAttestationMechanism().GetX509().CertificateChain = otherFile
	require.Error(t, a.CheckEnrollmentGroupAttestation(chainEg))

	// the same files in a record that is not in the configuration file
	otherEg := proto.Clone(eg).(*pb.EnrollmentGroup)
	otherEg.Id = uuid.NewString()
	require.Error(t, a.CheckEnrollmentGroup(otherEg))
	otherHub := proto.Clone(hub).(*pb.Hub)
	otherHub.Id = uuid.NewString()
	require.Error(t, a.CheckHub(otherHub))

	// the same record ID and files of another owner
	otherEg = proto.Clone(eg).(*pb.EnrollmentGroup)
	otherEg.Owner = "other"
	require.Error(t, a.CheckEnrollmentGroup(otherEg))
	otherHub = proto.Clone(hub).(*pb.Hub)
	otherHub.Owner = "other"
	require.Error(t, a.CheckHub(otherHub))

	// a hub with the ID of the enrollment group and vice versa: separate record types
	otherHub = proto.Clone(hub).(*pb.Hub)
	otherHub.Id = eg.GetId()
	require.Error(t, a.CheckHub(otherHub))
	otherEg = proto.Clone(eg).(*pb.EnrollmentGroup)
	otherEg.Id = hub.GetId()
	require.Error(t, a.CheckEnrollmentGroup(otherEg))

	// a configured path in another field of the record
	otherEg = proto.Clone(eg).(*pb.EnrollmentGroup)
	otherEg.AttestationMechanism.X509.CertificateChain = pskFile
	require.Error(t, a.CheckEnrollmentGroup(otherEg))

	// another file in a pre-configured record
	eg.PreSharedKey = otherFile
	require.Error(t, a.CheckEnrollmentGroup(eg))
	hub.Authorization.Provider.ClientSecret = otherFile
	require.Error(t, a.CheckHub(hub))

	// a pre-configured enrollment group that cannot be converted: the allowlist is not created
	require.NoError(t, os.Remove(pskFile))
	_, err = NewFileReferenceAllowlist(EnrollmentGroups{egCfg})
	require.Error(t, err)
}
