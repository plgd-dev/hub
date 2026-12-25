package pb_test

import (
	"testing"

	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
	"github.com/stretchr/testify/require"
)

func TestHubFileReferences(t *testing.T) {
	tests := []struct {
		name string
		hub  *pb.Hub
		want []pb.FileReference
	}{
		{
			name: "empty",
			hub:  &pb.Hub{},
		},
		{
			name: "data",
			hub: &pb.Hub{
				CertificateAuthority: &pb.GrpcClientConfig{Grpc: &pb.GrpcConnectionConfig{Tls: &pb.TlsConfig{
					CaPool: []string{"data:,ca"},
					Cert:   "data:,cert",
					Key:    "data:;base64,a2V5",
				}}},
				Authorization: &pb.AuthorizationConfig{Provider: &pb.AuthorizationProviderConfig{
					ClientSecret: "data:,secret",
					Http:         &pb.HttpConfig{Tls: &pb.TlsConfig{CaPool: []string{"data:,ca"}}},
				}},
			},
		},
		{
			name: "files",
			hub: &pb.Hub{
				CertificateAuthority: &pb.GrpcClientConfig{Grpc: &pb.GrpcConnectionConfig{Tls: &pb.TlsConfig{
					CaPool: []string{"data:,ca", "/ca.pem"},
					Cert:   "file:///cert.pem",
					Key:    "/key.pem",
				}}},
				Authorization: &pb.AuthorizationConfig{Provider: &pb.AuthorizationProviderConfig{
					ClientSecret: "secret",
					Http: &pb.HttpConfig{Tls: &pb.TlsConfig{
						CaPool: []string{"/http-ca.pem"},
						Cert:   "/http-cert.pem",
						Key:    "https://example.com/key",
					}},
				}},
			},
			want: []pb.FileReference{
				{Field: "certificateAuthority.grpc.tls.caPool[1]", Path: "/ca.pem"},
				{Field: "certificateAuthority.grpc.tls.cert", Path: "file:///cert.pem"},
				{Field: "certificateAuthority.grpc.tls.key", Path: "/key.pem"},
				{Field: "authorization.provider.clientSecret", Path: "secret"},
				{Field: "authorization.provider.http.tls.caPool[0]", Path: "/http-ca.pem"},
				{Field: "authorization.provider.http.tls.cert", Path: "/http-cert.pem"},
				{Field: "authorization.provider.http.tls.key", Path: "https://example.com/key"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.hub.FileReferences()
			require.Equal(t, tt.want, got)
			if len(tt.want) == 0 {
				require.NoError(t, pb.ValidateNoFileReferences(got))
				return
			}
			err := pb.ValidateNoFileReferences(got)
			require.Error(t, err)
			for _, r := range tt.want {
				require.Contains(t, err.Error(), r.Field)
				require.NotContains(t, err.Error(), r.Path)
			}
		})
	}
}

func TestEnrollmentGroupFileReferences(t *testing.T) {
	tests := []struct {
		name string
		eg   *pb.EnrollmentGroup
		want []pb.FileReference
	}{
		{
			name: "empty",
			eg:   &pb.EnrollmentGroup{},
		},
		{
			name: "data",
			eg: &pb.EnrollmentGroup{
				AttestationMechanism: &pb.AttestationMechanism{X509: &pb.X509Configuration{CertificateChain: "data:;base64,Y2hhaW4="}},
				PreSharedKey:         "data:,0123456789abcdef",
			},
		},
		{
			name: "files",
			eg: &pb.EnrollmentGroup{
				AttestationMechanism: &pb.AttestationMechanism{X509: &pb.X509Configuration{CertificateChain: "/chain.pem"}},
				PreSharedKey:         "/etc/psk",
			},
			want: []pb.FileReference{
				{Field: "attestationMechanism.x509.certificateChain", Path: "/chain.pem"},
				{Field: "preSharedKey", Path: "/etc/psk"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.eg.FileReferences()
			require.Equal(t, tt.want, got)
			err := pb.ValidateNoFileReferences(got)
			if len(tt.want) == 0 {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}
