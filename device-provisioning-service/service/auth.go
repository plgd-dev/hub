package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"slices"
	"time"

	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	pkgX509 "github.com/plgd-dev/hub/v2/pkg/security/x509"
)

type AuthHandler interface {
	// tls.Config overrides
	VerifyPeerCertificate(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error
	VerifyConnection(tls.ConnectionState) error

	GetChainsCache() *ChainsCache
}

// VerifiedPeer contains the verified certificate chains of a device and the IDs of the enrollment groups whose trust
// configuration verified the device certificate.
type VerifiedPeer struct {
	Chains   [][]*x509.Certificate
	GroupIDs []string
}

// ChainsCache stores the verified peers by the SHA-256 digest of all certificates presented by the peer.
type ChainsCache = cache.Cache[[sha256.Size]byte, *VerifiedPeer]

// chainsCacheKey returns the key of the certificates presented by the peer (the leaf certificate first). A handshake
// that presents other intermediate certificates for the same leaf certificate has another key, so it does not replace
// the verified peer of another handshake.
func chainsCacheKey(rawCerts [][]byte) [sha256.Size]byte {
	h := sha256.New()
	for _, raw := range rawCerts {
		var l [8]byte
		binary.BigEndian.PutUint64(l[:], uint64(len(raw)))
		_, _ = h.Write(l[:])
		_, _ = h.Write(raw)
	}
	var key [sha256.Size]byte
	copy(key[:], h.Sum(nil))
	return key
}

// loadVerifiedPeer returns the verified peer stored for the certificates presented by the peer.
// The stored leaf certificate must be equal to the leaf certificate of the peer.
func loadVerifiedPeer(c *ChainsCache, rawCerts [][]byte) *VerifiedPeer {
	if len(rawCerts) == 0 {
		return nil
	}
	v := c.Load(chainsCacheKey(rawCerts))
	if v == nil {
		return nil
	}
	peer := v.Data()
	if peer == nil || len(peer.Chains) == 0 || len(peer.Chains[0]) == 0 || !bytes.Equal(peer.Chains[0][0].Raw, rawCerts[0]) {
		return nil
	}
	return peer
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

type DefaultAuthHandler struct {
	config                Config
	chainsCache           *ChainsCache
	enrollmentGroupsCache *EnrollmentGroupsCache
}

func MakeDefaultAuthHandler(config Config, enrollmentGroupsCache *EnrollmentGroupsCache) DefaultAuthHandler {
	chainsCache := cache.NewCache[[sha256.Size]byte, *VerifiedPeer]()
	return DefaultAuthHandler{
		config:                config,
		chainsCache:           chainsCache,
		enrollmentGroupsCache: enrollmentGroupsCache,
	}
}

func (d DefaultAuthHandler) GetChainsCache() *ChainsCache {
	return d.chainsCache
}

func (d DefaultAuthHandler) VerifyPeerCertificate(rawCerts [][]byte, _ [][]*x509.Certificate) error {
	certs := make([]*x509.Certificate, 0, len(rawCerts))
	issuerNames := make([]string, 0, len(rawCerts))
	for _, rawCert := range rawCerts {
		cert, err := x509.ParseCertificate(rawCert)
		if err != nil {
			return pkgX509.NewError(nil, err)
		}
		certs = append(certs, cert)
		if !slices.Contains(issuerNames, cert.Issuer.CommonName) {
			issuerNames = append(issuerNames, cert.Issuer.CommonName)
		}
	}
	if len(certs) == 0 {
		return pkgX509.NewError(nil, errors.New("empty certificates"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), d.config.APIs.COAP.InactivityMonitor.Timeout)
	defer cancel()
	// the chains verified by the trust configurations of all candidate enrollment groups are collected, so the
	// selection of the enrollment group sees the groups of all owners that the certificate chains to
	var verifiedChains [][]*x509.Certificate
	var verifiedGroupIDs []string
	err := d.enrollmentGroupsCache.GetEnrollmentGroupsByIssuerNames(ctx, issuerNames, func(g *EnrollmentGroup) bool {
		currentTime := time.Now()
		if g.GetAttestationMechanism().GetX509().GetExpiredCertificateEnabled() {
			currentTime = certs[0].NotBefore.Add(certs[0].NotAfter.Sub(certs[0].NotBefore) / 2)
		}
		chains, err := verifyChain(certs, g.AttestationMechanismX509CertificateChain, currentTime)
		if err == nil {
			verifiedChains = appendChains(verifiedChains, chains)
			if !slices.Contains(verifiedGroupIDs, g.GetId()) {
				verifiedGroupIDs = append(verifiedGroupIDs, g.GetId())
			}
		}
		return true
	})
	if err != nil {
		return pkgX509.NewError([][]*x509.Certificate{certs}, err)
	}
	if len(verifiedChains) == 0 {
		return pkgX509.NewError([][]*x509.Certificate{certs}, errors.New("untrusted certificate"))
	}
	peer := &VerifiedPeer{Chains: verifiedChains, GroupIDs: verifiedGroupIDs}
	d.chainsCache.Store(chainsCacheKey(rawCerts), cache.NewElement(peer, time.Now().Add(d.config.APIs.COAP.InactivityMonitor.Timeout), nil))
	return nil
}

func (d DefaultAuthHandler) VerifyConnection(tls.ConnectionState) error {
	return nil
}
