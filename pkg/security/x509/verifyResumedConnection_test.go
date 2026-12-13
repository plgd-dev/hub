package x509_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"testing"

	pkgX509 "github.com/plgd-dev/hub/v2/pkg/security/x509"
	"github.com/stretchr/testify/require"
)

func TestVerifyResumedConnection(t *testing.T) {
	chains := [][]*x509.Certificate{{{Raw: []byte("leaf")}}}
	errRejected := errors.New("rejected")
	var calls int
	var gotChains [][]*x509.Certificate
	verify := pkgX509.VerifyResumedConnection(func(_ [][]byte, verifiedChains [][]*x509.Certificate) error {
		calls++
		gotChains = verifiedChains
		return errRejected
	})

	// A full handshake has already been verified by VerifyPeerCertificate.
	require.NoError(t, verify(tls.ConnectionState{VerifiedChains: chains}))
	require.Equal(t, 0, calls)

	require.ErrorIs(t, verify(tls.ConnectionState{DidResume: true, VerifiedChains: chains}), errRejected)
	require.Equal(t, 1, calls)
	require.Equal(t, chains, gotChains)
}
