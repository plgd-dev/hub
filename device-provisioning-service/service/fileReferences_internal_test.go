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

	a := NewFileReferenceAllowlist(EnrollmentGroups{egCfg})

	// records from the configuration file
	require.NoError(t, a.Check(eg.GetId(), eg.FileReferences()))
	require.NoError(t, a.Check(hub.GetId(), hub.FileReferences()))

	// records with inline data only
	require.NoError(t, a.Check(uuid.NewString(), nil))

	// the same files in a record that is not in the configuration file
	require.Error(t, a.Check(uuid.NewString(), eg.FileReferences()))
	require.Error(t, a.Check(uuid.NewString(), hub.FileReferences()))

	// another file in a pre-configured record
	eg.PreSharedKey = otherFile
	require.Error(t, a.Check(eg.GetId(), eg.FileReferences()))
	hub.Authorization.Provider.ClientSecret = otherFile
	require.Error(t, a.Check(hub.GetId(), hub.FileReferences()))

	// files of the pre-configured enrollment group are not allowed for its hub and vice versa
	require.Error(t, a.Check(hub.GetId(), []pb.FileReference{{Field: "preSharedKey", Path: pskFile}}))
	require.Error(t, a.Check(eg.GetId(), []pb.FileReference{{Field: "clientSecret", Path: secretFile}}))
}
