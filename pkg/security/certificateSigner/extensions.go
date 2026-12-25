package certificateSigner

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"slices"
)

var (
	oidExtensionExtendedKeyUsage = asn1.ObjectIdentifier{2, 5, 29, 37}
	oidExtKeyUsageServerAuth     = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 1}
	oidExtKeyUsageClientAuth     = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 2}
)

// defaultExtKeyUsages are used when the CSR does not request any allowed extended key usage.
var defaultExtKeyUsages = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}

// getAllowedExtKeyUsages returns the extended key usages requested by the CSR that the signer
// is allowed to issue: serverAuth, clientAuth and the identity certificate usage. Other requested
// usages are dropped.
func getAllowedExtKeyUsages(csr *x509.CertificateRequest) ([]x509.ExtKeyUsage, []asn1.ObjectIdentifier, error) {
	var extKeyUsage []x509.ExtKeyUsage
	var unknownExtKeyUsage []asn1.ObjectIdentifier
	for _, ext := range csr.Extensions {
		if !ext.Id.Equal(oidExtensionExtendedKeyUsage) {
			continue
		}
		var oids []asn1.ObjectIdentifier
		rest, err := asn1.Unmarshal(ext.Value, &oids)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid extended key usage extension: %w", err)
		}
		if len(rest) != 0 {
			return nil, nil, errors.New("invalid extended key usage extension: trailing data")
		}
		for _, oid := range oids {
			switch {
			case oid.Equal(oidExtKeyUsageServerAuth):
				if !slices.Contains(extKeyUsage, x509.ExtKeyUsageServerAuth) {
					extKeyUsage = append(extKeyUsage, x509.ExtKeyUsageServerAuth)
				}
			case oid.Equal(oidExtKeyUsageClientAuth):
				if !slices.Contains(extKeyUsage, x509.ExtKeyUsageClientAuth) {
					extKeyUsage = append(extKeyUsage, x509.ExtKeyUsageClientAuth)
				}
			case oid.Equal(ExtendedKeyUsage_IDENTITY_CERTIFICATE):
				if !slices.ContainsFunc(unknownExtKeyUsage, oid.Equal) {
					unknownExtKeyUsage = append(unknownExtKeyUsage, oid)
				}
			}
		}
	}
	if len(extKeyUsage) == 0 && len(unknownExtKeyUsage) == 0 {
		extKeyUsage = slices.Clone(defaultExtKeyUsages)
	}
	return extKeyUsage, unknownExtKeyUsage, nil
}

// getKeyUsage returns the key usage of an end-entity certificate for the given public key.
func getKeyUsage(publicKey crypto.PublicKey) x509.KeyUsage {
	switch publicKey.(type) {
	case *ecdsa.PublicKey:
		return x509.KeyUsageDigitalSignature | x509.KeyUsageKeyAgreement
	case *rsa.PublicKey:
		return x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment
	case ed25519.PublicKey:
		return x509.KeyUsageDigitalSignature
	}
	return x509.KeyUsageDigitalSignature
}
