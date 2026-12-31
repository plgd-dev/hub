package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"slices"
	"time"

	pkgX509 "github.com/plgd-dev/hub/v2/pkg/security/x509"
)

type AuthHandler interface {
	// tls.Config overrides
	VerifyPeerCertificate(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error
	VerifyConnection(tls.ConnectionState) error

	// VerifyPeer verifies the certificates presented by the peer (the leaf certificate first) and returns the
	// verified chains with the enrollment groups that verified them. A session verifies the certificates of its own
	// connection, so the result is not shared between handshakes.
	VerifyPeer(ctx context.Context, rawCerts [][]byte) (*VerifiedPeer, error)
}

// VerifiedPeer contains the verified certificate chains of a device and the IDs of the enrollment groups whose trust
// configuration verified the device certificate.
type VerifiedPeer struct {
	Chains [][]*x509.Certificate
	// GroupIDs are the IDs of the groups that verified the peer during the handshake; the selection of the enrollment
	// group verifies the Certificates by the current groups again
	GroupIDs []string
	// Certificates are the certificates presented by the peer, the selected enrollment group verifies them again, so
	// a group that was changed after the verification is not used with the result of the verification
	Certificates []*x509.Certificate
	// IssuerNames are the issuer names of the certificates presented by the peer, the enrollment groups with these
	// lead certificate names are candidates also if they did not verify the device
	IssuerNames []string
}

func equalChains(a, b []*x509.Certificate) bool {
	return slices.EqualFunc(a, b, func(x, y *x509.Certificate) bool {
		return x.Equal(y)
	})
}

// appendChains appends the chains that are not in the list yet.
func appendChains(list, chains [][]*x509.Certificate) [][]*x509.Certificate {
	for _, chain := range chains {
		if !slices.ContainsFunc(list, func(c []*x509.Certificate) bool { return equalChains(c, chain) }) {
			list = append(list, chain)
		}
	}
	return list
}

func verifyChain(certificates, certificatesAuthority []*x509.Certificate, currentTime time.Time) ([][]*x509.Certificate, error) {
	chains, err := pkgX509.Verify(certificates, certificatesAuthority, false, x509.VerifyOptions{
		CurrentTime: currentTime,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		return nil, err
	}
	certificate := certificates[0]
	// verify EKU manually
	ekuHasClient := false
	for _, eku := range certificate.ExtKeyUsage {
		if eku == x509.ExtKeyUsageClientAuth {
			ekuHasClient = true
		}
	}
	if !ekuHasClient {
		return nil, errors.New("not contains ExtKeyUsageClientAuth")
	}
	return chains, nil
}

// verifyByEnrollmentGroup verifies the certificates by the trust configuration of the enrollment group.
func verifyByEnrollmentGroup(certs []*x509.Certificate, g *EnrollmentGroup) ([][]*x509.Certificate, error) {
	if len(certs) == 0 {
		return nil, errors.New("empty certificates")
	}
	currentTime := time.Now()
	if g.GetAttestationMechanism().GetX509().GetExpiredCertificateEnabled() {
		currentTime = certs[0].NotBefore.Add(certs[0].NotAfter.Sub(certs[0].NotBefore) / 2)
	}
	return verifyChain(certs, g.AttestationMechanismX509CertificateChain, currentTime)
}

type DefaultAuthHandler struct {
	config                Config
	enrollmentGroupsCache *EnrollmentGroupsCache
}

func MakeDefaultAuthHandler(config Config, enrollmentGroupsCache *EnrollmentGroupsCache) DefaultAuthHandler {
	return DefaultAuthHandler{
		config:                config,
		enrollmentGroupsCache: enrollmentGroupsCache,
	}
}

func (d DefaultAuthHandler) VerifyPeerCertificate(rawCerts [][]byte, _ [][]*x509.Certificate) error {
	ctx, cancel := context.WithTimeout(context.Background(), d.config.APIs.COAP.InactivityMonitor.Timeout)
	defer cancel()
	_, err := d.VerifyPeer(ctx, rawCerts)
	return err
}

func (d DefaultAuthHandler) VerifyPeer(ctx context.Context, rawCerts [][]byte) (*VerifiedPeer, error) {
	certs := make([]*x509.Certificate, 0, len(rawCerts))
	issuerNames := make([]string, 0, len(rawCerts))
	for _, rawCert := range rawCerts {
		cert, err := x509.ParseCertificate(rawCert)
		if err != nil {
			return nil, pkgX509.NewError(nil, err)
		}
		certs = append(certs, cert)
		if !slices.Contains(issuerNames, cert.Issuer.CommonName) {
			issuerNames = append(issuerNames, cert.Issuer.CommonName)
		}
	}
	if len(certs) == 0 {
		return nil, pkgX509.NewError(nil, errors.New("empty certificates"))
	}
	// the chains verified by the trust configurations of all candidate enrollment groups are collected, so the
	// selection of the enrollment group sees the groups of all owners that the certificate chains to
	var verifiedChains [][]*x509.Certificate
	var verifiedGroupIDs []string
	err := d.enrollmentGroupsCache.GetEnrollmentGroupsByIssuerNames(ctx, issuerNames, func(g *EnrollmentGroup) bool {
		chains, err := verifyByEnrollmentGroup(certs, g)
		if err == nil {
			verifiedChains = appendChains(verifiedChains, chains)
			if !slices.Contains(verifiedGroupIDs, g.GetId()) {
				verifiedGroupIDs = append(verifiedGroupIDs, g.GetId())
			}
		}
		return true
	})
	if err != nil {
		return nil, pkgX509.NewError([][]*x509.Certificate{certs}, err)
	}
	if len(verifiedChains) == 0 {
		return nil, pkgX509.NewError([][]*x509.Certificate{certs}, errors.New("untrusted certificate"))
	}
	return &VerifiedPeer{Chains: verifiedChains, GroupIDs: verifiedGroupIDs, Certificates: certs, IssuerNames: issuerNames}, nil
}

func (d DefaultAuthHandler) VerifyConnection(tls.ConnectionState) error {
	return nil
}
