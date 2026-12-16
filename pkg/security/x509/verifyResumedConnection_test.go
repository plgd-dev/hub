package x509_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"

	pkgX509 "github.com/plgd-dev/hub/v2/pkg/security/x509"
	"github.com/stretchr/testify/require"
)

func TestVerifyResumedConnection(t *testing.T) {
	leaf := &x509.Certificate{Raw: []byte("leaf")}
	chains := [][]*x509.Certificate{{leaf}}
	errRejected := errors.New("rejected")
	var calls int
	var gotRaw [][]byte
	var gotChains [][]*x509.Certificate
	verify := pkgX509.VerifyResumedConnection(func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
		calls++
		gotRaw = rawCerts
		gotChains = verifiedChains
		return errRejected
	})

	// A full handshake has already been verified by VerifyPeerCertificate.
	require.NoError(t, verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: chains}))
	// A resumed session without a peer certificate is not verified, as a full
	// handshake of a server that does not request one is not either.
	require.NoError(t, verify(tls.ConnectionState{DidResume: true}))
	require.Equal(t, 0, calls)

	require.ErrorIs(t, verify(tls.ConnectionState{DidResume: true, PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: chains}), errRejected)
	require.Equal(t, 1, calls)
	require.Equal(t, [][]byte{leaf.Raw}, gotRaw)
	require.Equal(t, chains, gotChains)
}

type testPKI struct {
	roots      *x509.CertPool
	serverCert tls.Certificate
	clientCert tls.Certificate
	clientLeaf *x509.Certificate
}

func newTestCertificate(t *testing.T, template, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	if parent == nil {
		parent, parentKey = template, key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, cert
}

func newTestPKI(t *testing.T) testPKI {
	t.Helper()
	notBefore := time.Now().Add(-time.Hour)
	notAfter := time.Now().Add(time.Hour)
	caTLS, ca := newTestCertificate(t, &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}, nil, nil)
	caKey, ok := caTLS.PrivateKey.(*ecdsa.PrivateKey)
	require.True(t, ok)
	serverCert, _ := newTestCertificate(t, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, caKey)
	clientCert, clientLeaf := newTestCertificate(t, &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "client"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca, caKey)
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return testPKI{roots: roots, serverCert: serverCert, clientCert: clientCert, clientLeaf: clientLeaf}
}

// handshake runs a TLS handshake over a loopback connection and lets the
// client receive the session ticket. It returns the server's handshake error
// and whether the session was resumed.
func handshake(t *testing.T, serverCfg, clientCfg *tls.Config) (bool, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() {
		_ = listener.Close()
	}()
	type result struct {
		resumed bool
		err     error
	}
	serverDone := make(chan result, 1)
	go func() {
		conn, errA := listener.Accept()
		if errA != nil {
			serverDone <- result{err: errA}
			return
		}
		srv := tls.Server(conn, serverCfg)
		errH := srv.HandshakeContext(ctx)
		if errH == nil {
			// The client reads this byte after the session ticket.
			_, errH = srv.Write([]byte{1})
		}
		serverDone <- result{resumed: srv.ConnectionState().DidResume, err: errH}
		_ = srv.Close()
	}()
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	cli := tls.Client(conn, clientCfg)
	if errH := cli.HandshakeContext(ctx); errH == nil {
		_, _ = cli.Read(make([]byte, 1))
	}
	_ = cli.Close()
	res := <-serverDone
	return res.resumed, res.err
}

// newResumptionTestConfigs returns TLS 1.3 server and client configurations where the server
// verifies the client certificate chain with verifyChain on every handshake, resumed ones included.
func newResumptionTestConfigs(pki testPKI, clientAuth tls.ClientAuthType, clientCert bool, verifyChain func([]*x509.Certificate) error) (*tls.Config, *tls.Config) {
	verifyPeerCertificate := func(_ [][]byte, chains [][]*x509.Certificate) error {
		if len(chains) == 0 {
			return errors.New("empty chains")
		}
		return verifyChain(chains[0])
	}
	serverCfg := &tls.Config{
		MinVersion:            tls.VersionTLS13,
		Certificates:          []tls.Certificate{pki.serverCert},
		ClientCAs:             pki.roots,
		ClientAuth:            clientAuth,
		VerifyPeerCertificate: verifyPeerCertificate,
		VerifyConnection:      pkgX509.VerifyResumedConnection(verifyPeerCertificate),
	}
	clientCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		RootCAs:            pki.roots,
		ServerName:         "localhost",
		ClientSessionCache: tls.NewLRUClientSessionCache(1),
	}
	if clientCert {
		clientCfg.Certificates = []tls.Certificate{pki.clientCert}
	}
	return serverCfg, clientCfg
}

func TestVerifyResumedConnectionTLSHandshake(t *testing.T) {
	pki := newTestPKI(t)
	errRevoked := errors.New("certificate revoked")

	tests := []struct {
		name       string
		clientAuth tls.ClientAuthType
		clientCert bool
		revoke     bool
		wantErr    bool
	}{
		{name: "resumed session of a valid client certificate", clientAuth: tls.RequireAndVerifyClientCert, clientCert: true},
		{name: "resumed session of a revoked client certificate", clientAuth: tls.RequireAndVerifyClientCert, clientCert: true, revoke: true, wantErr: true},
		{name: "resumed session without client certificates", clientAuth: tls.NoClientCert, revoke: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var revoked atomic.Bool
			serverCfg, clientCfg := newResumptionTestConfigs(pki, tt.clientAuth, tt.clientCert, func(chain []*x509.Certificate) error {
				if revoked.Load() && chain[0].Equal(pki.clientLeaf) {
					return errRevoked
				}
				return nil
			})

			resumed, err := handshake(t, serverCfg, clientCfg)
			require.NoError(t, err)
			require.False(t, resumed)

			revoked.Store(tt.revoke)
			resumed, err = handshake(t, serverCfg, clientCfg)
			if tt.wantErr {
				require.ErrorIs(t, err, errRevoked)
				return
			}
			require.NoError(t, err)
			require.True(t, resumed)
		})
	}
}
