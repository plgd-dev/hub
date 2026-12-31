package certificateSigner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"testing"
	"time"

	pkgX509 "github.com/plgd-dev/hub/v2/pkg/security/x509"
	"github.com/stretchr/testify/require"
)

type csrExtensions struct {
	isCA                  bool
	keyUsage              x509.KeyUsage
	extKeyUsage           []asn1.ObjectIdentifier
	crlDistributionPoints []string
	dnsNames              []string
	ipAddresses           []net.IP
	uris                  []*url.URL
	emailAddresses        []string
}

func marshalExtension(t *testing.T, id asn1.ObjectIdentifier, critical bool, val any) pkix.Extension {
	v, err := asn1.Marshal(val)
	require.NoError(t, err)
	return pkix.Extension{Id: id, Critical: critical, Value: v}
}

func createCSRWithExtensions(t *testing.T, commonName string, exts csrExtensions) ([]byte, *ecdsa.PrivateKey) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	var extraExtensions []pkix.Extension
	if exts.isCA {
		type basicConstraints struct {
			IsCA bool `asn1:"optional"`
		}
		extraExtensions = append(extraExtensions, marshalExtension(t, asn1.ObjectIdentifier{2, 5, 29, 19}, true, basicConstraints{IsCA: true}))
	}
	if exts.keyUsage != 0 {
		var a [2]byte
		a[0] = reverseBitsInAByte(byte(exts.keyUsage))
		a[1] = reverseBitsInAByte(byte(exts.keyUsage >> 8))
		l := 1
		if a[1] != 0 {
			l = 2
		}
		extraExtensions = append(extraExtensions, marshalExtension(t, asn1.ObjectIdentifier{2, 5, 29, 15}, true, asn1.BitString{Bytes: a[:l], BitLength: l * 8}))
	}
	if len(exts.extKeyUsage) > 0 {
		extraExtensions = append(extraExtensions, marshalExtension(t, oidExtensionExtendedKeyUsage, false, exts.extKeyUsage))
	}
	if len(exts.crlDistributionPoints) > 0 {
		type distributionPointName struct {
			FullName []asn1.RawValue `asn1:"optional,tag:0"`
		}
		type distributionPoint struct {
			DistributionPoint distributionPointName `asn1:"optional,tag:0"`
		}
		dps := make([]distributionPoint, 0, len(exts.crlDistributionPoints))
		for _, dp := range exts.crlDistributionPoints {
			dps = append(dps, distributionPoint{
				DistributionPoint: distributionPointName{
					FullName: []asn1.RawValue{{Tag: 6, Class: asn1.ClassContextSpecific, Bytes: []byte(dp)}},
				},
			})
		}
		extraExtensions = append(extraExtensions, marshalExtension(t, asn1.ObjectIdentifier{2, 5, 29, 31}, false, dps))
	}
	template := x509.CertificateRequest{
		Subject:         pkix.Name{CommonName: commonName},
		DNSNames:        exts.dnsNames,
		IPAddresses:     exts.ipAddresses,
		URIs:            exts.uris,
		EmailAddresses:  exts.emailAddresses,
		ExtraExtensions: extraExtensions,
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &template, priv)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), priv
}

func reverseBitsInAByte(in byte) byte {
	b1 := in>>4 | in<<4
	b2 := b1>>2&0x33 | b1<<2&0xcc
	return b2>>1&0x55 | b2<<1&0xaa
}

func newTestSigners(t *testing.T, crlDistributionPoints []string) (*x509.Certificate, map[string]*CertificateSigner) {
	caBlock, _ := pem.Decode(IdentityIntermediateCA)
	require.NotEmpty(t, caBlock)
	ca, err := x509.ParseCertificates(caBlock.Bytes)
	require.NoError(t, err)
	caKeyBlock, _ := pem.Decode(IdentityIntermediateCAKey)
	require.NotEmpty(t, caKeyBlock)
	caKey, err := x509.ParseECPrivateKey(caKeyBlock.Bytes)
	require.NoError(t, err)
	opts := []Opt{
		WithNotBefore(time.Now()),
		WithNotAfter(time.Now().Add(time.Hour)),
		WithCRLDistributionPoints(crlDistributionPoints),
	}
	basic, err := New(ca, caKey, opts...)
	require.NoError(t, err)
	identity, err := NewIdentityCertificateSigner(ca, caKey, opts...)
	require.NoError(t, err)
	return ca[0], map[string]*CertificateSigner{
		"basic":    basic,
		"identity": identity,
	}
}

func TestSignIgnoresCSRExtensions(t *testing.T) {
	crlDistributionPoints := []string{"https://crl.example.com/crl"}
	ca, signers := newTestSigners(t, crlDistributionPoints)

	oidCodeSigning := asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 3}
	oidOCSPSigning := asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 9}
	oidAnyExtKeyUsage := asn1.ObjectIdentifier{2, 5, 29, 37, 0}
	sanURI, err := url.Parse("https://attacker.example.com")
	require.NoError(t, err)

	type want struct {
		err                map[string]bool
		extKeyUsage        map[string][]x509.ExtKeyUsage
		unknownExtKeyUsage map[string][]asn1.ObjectIdentifier
		dnsNames           map[string][]string
	}
	tests := []struct {
		name string
		exts csrExtensions
		want want
	}{
		{
			name: "no extensions",
			want: want{
				extKeyUsage: map[string][]x509.ExtKeyUsage{
					"basic":    {x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
					"identity": {x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
				},
				unknownExtKeyUsage: map[string][]asn1.ObjectIdentifier{
					"identity": {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
				},
			},
		},
		{
			name: "CA basic constraints and keyCertSign",
			exts: csrExtensions{
				isCA:     true,
				keyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			},
			want: want{
				extKeyUsage: map[string][]x509.ExtKeyUsage{
					"basic":    {x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
					"identity": {x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
				},
				unknownExtKeyUsage: map[string][]asn1.ObjectIdentifier{
					"identity": {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
				},
			},
		},
		{
			name: "CRL distribution point",
			exts: csrExtensions{
				crlDistributionPoints: []string{"https://attacker.example.com/crl"},
			},
			want: want{
				extKeyUsage: map[string][]x509.ExtKeyUsage{
					"basic":    {x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
					"identity": {x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
				},
				unknownExtKeyUsage: map[string][]asn1.ObjectIdentifier{
					"identity": {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
				},
			},
		},
		{
			name: "identity extended key usage only",
			exts: csrExtensions{
				extKeyUsage: []asn1.ObjectIdentifier{ExtendedKeyUsage_IDENTITY_CERTIFICATE},
			},
			want: want{
				extKeyUsage: map[string][]x509.ExtKeyUsage{
					"identity": {x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
				},
				unknownExtKeyUsage: map[string][]asn1.ObjectIdentifier{
					"basic":    {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
					"identity": {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
				},
			},
		},
		{
			name: "not allowed extended key usages",
			exts: csrExtensions{
				extKeyUsage: []asn1.ObjectIdentifier{oidCodeSigning, oidOCSPSigning, oidAnyExtKeyUsage, oidExtKeyUsageClientAuth},
			},
			want: want{
				extKeyUsage: map[string][]x509.ExtKeyUsage{
					"basic":    {x509.ExtKeyUsageClientAuth},
					"identity": {x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
				},
				unknownExtKeyUsage: map[string][]asn1.ObjectIdentifier{
					"identity": {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
				},
			},
		},
		{
			name: "only not allowed extended key usages",
			exts: csrExtensions{
				extKeyUsage: []asn1.ObjectIdentifier{oidCodeSigning},
			},
			want: want{
				err: map[string]bool{
					// the default usages are not added to a certificate restricted to another usage
					"basic": true,
				},
				extKeyUsage: map[string][]x509.ExtKeyUsage{
					"identity": {x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
				},
				unknownExtKeyUsage: map[string][]asn1.ObjectIdentifier{
					"identity": {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
				},
			},
		},
		{
			name: "subject alternative names",
			exts: csrExtensions{
				dnsNames:       []string{"attacker.example.com"},
				ipAddresses:    []net.IP{net.ParseIP("10.0.0.1")},
				uris:           []*url.URL{sanURI},
				emailAddresses: []string{"attacker@example.com"},
			},
			want: want{
				extKeyUsage: map[string][]x509.ExtKeyUsage{
					"basic":    {x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
					"identity": {x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
				},
				unknownExtKeyUsage: map[string][]asn1.ObjectIdentifier{
					"identity": {ExtendedKeyUsage_IDENTITY_CERTIFICATE},
				},
				dnsNames: map[string][]string{
					"basic": {"attacker.example.com"},
				},
			},
		},
	}

	for _, tt := range tests {
		for signerName, signer := range signers {
			t.Run(tt.name+"/"+signerName, func(t *testing.T) {
				csr, priv := createCSRWithExtensions(t, "uuid:00000000-0000-0000-0000-000000000001", tt.exts)
				got, err := signer.Sign(context.Background(), csr)
				if tt.want.err[signerName] {
					require.Error(t, err)
					return
				}
				require.NoError(t, err)
				certs, err := pkgX509.ParseX509(got)
				require.NoError(t, err)
				require.NotEmpty(t, certs)
				cert := certs[0]

				require.True(t, cert.BasicConstraintsValid)
				require.False(t, cert.IsCA)
				require.Equal(t, x509.KeyUsageDigitalSignature|x509.KeyUsageKeyAgreement, cert.KeyUsage)
				require.Zero(t, cert.KeyUsage&(x509.KeyUsageCertSign|x509.KeyUsageCRLSign))
				require.Equal(t, crlDistributionPoints, cert.CRLDistributionPoints)
				require.Equal(t, tt.want.extKeyUsage[signerName], cert.ExtKeyUsage)
				require.Equal(t, tt.want.unknownExtKeyUsage[signerName], cert.UnknownExtKeyUsage)
				require.Equal(t, tt.want.dnsNames[signerName], cert.DNSNames)
				if signerName == "identity" {
					require.Empty(t, cert.IPAddresses)
					require.Empty(t, cert.URIs)
					require.Empty(t, cert.EmailAddresses)
				}

				// the issued certificate must not be usable as an issuer
				leafTemplate := x509.Certificate{
					SerialNumber: big.NewInt(1),
					Subject:      pkix.Name{CommonName: "uuid:00000000-0000-0000-0000-000000000002"},
					DNSNames:     []string{"service.example.com"},
					NotBefore:    time.Now(),
					NotAfter:     time.Now().Add(time.Hour),
					ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
				}
				leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
				require.NoError(t, err)
				leafDER, err := x509.CreateCertificate(rand.Reader, &leafTemplate, cert, &leafKey.PublicKey, priv)
				require.NoError(t, err)
				leaf, err := x509.ParseCertificate(leafDER)
				require.NoError(t, err)
				roots := x509.NewCertPool()
				roots.AddCert(ca)
				intermediates := x509.NewCertPool()
				intermediates.AddCert(cert)
				_, err = leaf.Verify(x509.VerifyOptions{
					Roots:         roots,
					Intermediates: intermediates,
					KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
				})
				require.Error(t, err)
			})
		}
	}
}
