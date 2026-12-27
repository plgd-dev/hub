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

// parseExtKeyUsageExtension returns the OIDs of an extended key usage extension.
func parseExtKeyUsageExtension(value []byte) ([]asn1.ObjectIdentifier, error) {
	var oids []asn1.ObjectIdentifier
	rest, err := asn1.Unmarshal(value, &oids)
	if err != nil {
		return nil, fmt.Errorf("invalid extended key usage extension: %w", err)
	}
	if len(rest) != 0 {
		return nil, errors.New("invalid extended key usage extension: trailing data")
	}
	return oids, nil
}

// allowedExtKeyUsages collects the allowed extended key usages without duplicates.
type allowedExtKeyUsages struct {
	extKeyUsage        []x509.ExtKeyUsage
	unknownExtKeyUsage []asn1.ObjectIdentifier
}

func (a *allowedExtKeyUsages) addExtKeyUsage(u x509.ExtKeyUsage) {
	if !slices.Contains(a.extKeyUsage, u) {
		a.extKeyUsage = append(a.extKeyUsage, u)
	}
}

func (a *allowedExtKeyUsages) add(oid asn1.ObjectIdentifier) {
	switch {
	case oid.Equal(oidExtKeyUsageServerAuth):
		a.addExtKeyUsage(x509.ExtKeyUsageServerAuth)
	case oid.Equal(oidExtKeyUsageClientAuth):
		a.addExtKeyUsage(x509.ExtKeyUsageClientAuth)
	case oid.Equal(ExtendedKeyUsage_IDENTITY_CERTIFICATE):
		if !slices.ContainsFunc(a.unknownExtKeyUsage, oid.Equal) {
			a.unknownExtKeyUsage = append(a.unknownExtKeyUsage, oid)
		}
	}
}

// getAllowedExtKeyUsages returns the extended key usages requested by the CSR that the signer
// is allowed to issue: serverAuth, clientAuth and the identity certificate usage. Other requested
// usages are dropped.
func getAllowedExtKeyUsages(csr *x509.CertificateRequest) ([]x509.ExtKeyUsage, []asn1.ObjectIdentifier, error) {
	var allowed allowedExtKeyUsages
	for _, ext := range csr.Extensions {
		if !ext.Id.Equal(oidExtensionExtendedKeyUsage) {
			continue
		}
		oids, err := parseExtKeyUsageExtension(ext.Value)
		if err != nil {
			return nil, nil, err
		}
		for _, oid := range oids {
			allowed.add(oid)
		}
	}
	if len(allowed.extKeyUsage) == 0 && len(allowed.unknownExtKeyUsage) == 0 {
		allowed.extKeyUsage = slices.Clone(defaultExtKeyUsages)
	}
	return allowed.extKeyUsage, allowed.unknownExtKeyUsage, nil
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
