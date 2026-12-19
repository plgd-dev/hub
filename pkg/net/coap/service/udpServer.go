package service

import (
	"crypto/tls"
	"fmt"

	piondtls "github.com/pion/dtls/v4"
	cryptosuite "github.com/pion/dtls/v4/pkg/crypto/ciphersuite"
	coapDtls "github.com/plgd-dev/go-coap/v3/dtls"
	coapDtlsServer "github.com/plgd-dev/go-coap/v3/dtls/server"
	"github.com/plgd-dev/go-coap/v3/net"
	"github.com/plgd-dev/go-coap/v3/options"
	coapTcpServer "github.com/plgd-dev/go-coap/v3/tcp/server"
	coapUdpClient "github.com/plgd-dev/go-coap/v3/udp/client"
	coapUdpServer "github.com/plgd-dev/go-coap/v3/udp/server"
	"github.com/plgd-dev/hub/v2/pkg/fn"
	"github.com/plgd-dev/hub/v2/pkg/fsnotify"
	"github.com/plgd-dev/hub/v2/pkg/log"
	certManagerServer "github.com/plgd-dev/hub/v2/pkg/security/certManager/server"
	"go.opentelemetry.io/otel/trace"
)

type dtlsListener struct {
	coapDtlsServer.Listener
	close func()
}

type dtlsServer struct {
	coapServer *coapDtlsServer.Server
	listener   *dtlsListener
}

func (s *dtlsServer) Serve() error {
	return ignoreServerClosed(s.coapServer.Serve(s.listener))
}

func (s *dtlsServer) Close() error {
	s.coapServer.Stop()
	s.listener.close()
	return nil
}

type udpListener struct {
	*net.UDPConn
	close func()
}

type udpServer struct {
	coapServer *coapUdpServer.Server
	listener   *udpListener
}

func (s *udpServer) Serve() error {
	return ignoreServerClosed(s.coapServer.Serve(s.listener.UDPConn))
}

func (s *udpServer) Close() error {
	s.coapServer.Stop()
	s.listener.close()
	return nil
}

func newUDPListener(config Config, logger log.Logger) (*udpListener, error) {
	listener, err := net.NewListenUDP("udp", config.Addr)
	if err != nil {
		return nil, fmt.Errorf("cannot create udp listener: %w", err)
	}
	closeListener := func() {
		if err := listener.Close(); err != nil {
			logger.Errorf("failed to close udp listener: %v", err)
		}
	}
	return &udpListener{
		UDPConn: listener,
		close:   closeListener,
	}, nil
}

var mapDTLSClientAuth = map[tls.ClientAuthType]piondtls.ClientAuthType{
	tls.NoClientCert:               piondtls.NoClientCert,
	tls.RequestClientCert:          piondtls.RequestClientCert,
	tls.RequireAnyClientCert:       piondtls.RequireAnyClientCert,
	tls.VerifyClientCertIfGiven:    piondtls.VerifyClientCertIfGiven,
	tls.RequireAndVerifyClientCert: piondtls.RequireAndVerifyClientCert,
}

func toDTLSClientAuth(t tls.ClientAuthType) piondtls.ClientAuthType {
	return mapDTLSClientAuth[t]
}

// dtlsCipherSuites are the DTLS 1.2 cipher suites of OCF devices with certificates.
var dtlsCipherSuites = []cryptosuite.ID{
	cryptosuite.TLS_ECDHE_ECDSA_WITH_AES_128_CCM,
	cryptosuite.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	cryptosuite.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
}

// tlsConfigToDTLSOptions converts the options of tlsConfig shared by DTLS clients and servers.
func tlsConfigToDTLSOptions(tlsConfig *tls.Config) []piondtls.Option {
	opts := []piondtls.Option{
		piondtls.WithCipherSuites(dtlsCipherSuites...),
		piondtls.WithInsecureSkipVerify(tlsConfig.InsecureSkipVerify),
	}
	if tlsConfig.RootCAs != nil {
		opts = append(opts, piondtls.WithRootCAs(tlsConfig.RootCAs))
	}
	if len(tlsConfig.Certificates) > 0 {
		opts = append(opts, piondtls.WithCertificates(tlsConfig.Certificates...))
	}
	if tlsConfig.VerifyPeerCertificate != nil {
		opts = append(opts, piondtls.WithVerifyPeerCertificate(tlsConfig.VerifyPeerCertificate))
	}
	return opts
}

// TLSConfigToDTLSServerOptions converts the server side of tlsConfig to pion/dtls options.
func TLSConfigToDTLSServerOptions(tlsConfig *tls.Config, opts ...piondtls.ServerOption) net.DTLSv4ServerOptions {
	shared := tlsConfigToDTLSOptions(tlsConfig)
	serverOpts := make([]piondtls.ServerOption, 0, len(shared)+3+len(opts))
	for _, o := range shared {
		serverOpts = append(serverOpts, o)
	}
	serverOpts = append(serverOpts, piondtls.WithClientAuth(toDTLSClientAuth(tlsConfig.ClientAuth)))
	if tlsConfig.ClientCAs != nil {
		serverOpts = append(serverOpts, piondtls.WithClientCAs(tlsConfig.ClientCAs))
	}
	if tlsConfig.GetCertificate != nil {
		serverOpts = append(serverOpts, piondtls.WithGetCertificate(func(chi *piondtls.ClientHelloInfo) (*tls.Certificate, error) {
			return tlsConfig.GetCertificate(&tls.ClientHelloInfo{ServerName: chi.ServerName})
		}))
	}
	serverOpts = append(serverOpts, opts...)
	return net.NewDTLSv4ServerOptions(serverOpts...)
}

// TLSConfigToDTLSClientOptions converts the client side of tlsConfig to pion/dtls options. The server
// certificate is verified against tlsConfig.ServerName, or against the dialed host when it is empty.
func TLSConfigToDTLSClientOptions(tlsConfig *tls.Config, opts ...piondtls.ClientOption) coapDtls.DTLSv4ClientOptions {
	shared := tlsConfigToDTLSOptions(tlsConfig)
	clientOpts := make([]piondtls.ClientOption, 0, len(shared)+1+len(opts))
	for _, o := range shared {
		clientOpts = append(clientOpts, o)
	}
	if tlsConfig.GetClientCertificate != nil {
		clientOpts = append(clientOpts, piondtls.WithGetClientCertificate(func(cri *piondtls.CertificateRequestInfo) (*tls.Certificate, error) {
			return tlsConfig.GetClientCertificate(&tls.CertificateRequestInfo{AcceptableCAs: cri.AcceptableCAs})
		}))
	}
	clientOpts = append(clientOpts, opts...)
	return coapDtls.NewDTLSv4ClientOptions(clientOpts...).WithServerName(tlsConfig.ServerName)
}

func newDTLSListener(config Config, serviceOpts Options, fileWatcher *fsnotify.Watcher, logger log.Logger, tracerProvider trace.TracerProvider) (*dtlsListener, error) {
	var closeListener fn.FuncList
	coapsTLS, err := certManagerServer.New(config.TLS.Embedded, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, fmt.Errorf("cannot create tls cert manager: %w", err)
	}
	closeListener.AddFunc(coapsTLS.Close)
	tlsCfg := coapsTLS.GetTLSConfig()
	if serviceOpts.OverrideTLSConfig != nil {
		tlsCfg = serviceOpts.OverrideTLSConfig(tlsCfg, coapsTLS.VerifyByCRL)
	}
	dtlsCfg := TLSConfigToDTLSServerOptions(tlsCfg, piondtls.WithLoggerFactory(logger.DTLSLoggerFactory()))
	listener, err := net.NewDTLSListener("udp", config.Addr, dtlsCfg)
	if err != nil {
		closeListener.Execute()
		return nil, fmt.Errorf("cannot create dtls listener: %w", err)
	}
	closeListener.AddFunc(func() {
		if err := listener.Close(); err != nil {
			logger.Errorf("failed to close dtls listener: %v", err)
		}
	})

	return &dtlsListener{
		Listener: listener,
		close:    closeListener.ToFunction(),
	}, nil
}

func newDTLSServer(config Config, serviceOpts Options, fileWatcher *fsnotify.Watcher, logger log.Logger, tracerProvider trace.TracerProvider, opts ...interface {
	coapTcpServer.Option
	coapDtlsServer.Option
	coapUdpServer.Option
},
) (*dtlsServer, error) {
	listener, err := newDTLSListener(config, serviceOpts, fileWatcher, logger, tracerProvider)
	if err != nil {
		return nil, fmt.Errorf("cannot create listener: %w", err)
	}
	dtlsOpts := make([]coapDtlsServer.Option, 0, 5+len(opts))
	if config.MaxPendingHandshakes != nil {
		dtlsOpts = append(dtlsOpts, options.WithMaxPendingHandshakes(*config.MaxPendingHandshakes))
	}
	if serviceOpts.OnNewConnection != nil {
		dtlsOpts = append(dtlsOpts, options.WithOnNewConn(func(coapConn *coapUdpClient.Conn) {
			serviceOpts.OnNewConnection(coapConn)
		}))
	}
	if config.InactivityMonitor != nil {
		dtlsOpts = append(dtlsOpts, options.WithInactivityMonitor(config.InactivityMonitor.Timeout, func(cc *coapUdpClient.Conn) {
			serviceOpts.OnInactivityConnection(cc)
		}), options.WithTransmission(1, config.InactivityMonitor.Timeout, 2))
	}
	if config.KeepAlive != nil {
		dtlsOpts = append(dtlsOpts, options.WithKeepAlive(1, config.KeepAlive.Timeout, func(cc *coapUdpClient.Conn) {
			serviceOpts.OnInactivityConnection(cc)
		}), options.WithTransmission(1, config.KeepAlive.Timeout, 2))
	}
	for _, o := range opts {
		dtlsOpts = append(dtlsOpts, o)
	}
	return &dtlsServer{
		coapServer: coapDtlsServer.New(dtlsOpts...),
		listener:   listener,
	}, nil
}

func newUDPServer(config Config, serviceOpts Options, logger log.Logger, opts ...interface {
	coapTcpServer.Option
	coapDtlsServer.Option
	coapUdpServer.Option
},
) (*udpServer, error) {
	listener, err := newUDPListener(config, logger)
	if err != nil {
		return nil, fmt.Errorf("cannot create listener: %w", err)
	}
	udpOpts := make([]coapUdpServer.Option, 0, 4)
	if serviceOpts.OnNewConnection != nil {
		udpOpts = append(udpOpts, options.WithOnNewConn(func(coapConn *coapUdpClient.Conn) {
			serviceOpts.OnNewConnection(coapConn)
		}))
	}
	if config.InactivityMonitor != nil {
		udpOpts = append(udpOpts, options.WithInactivityMonitor(config.InactivityMonitor.Timeout, func(cc *coapUdpClient.Conn) {
			serviceOpts.OnInactivityConnection(cc)
		}), options.WithTransmission(1, config.InactivityMonitor.Timeout, 2))
	}
	if config.KeepAlive != nil {
		udpOpts = append(udpOpts, options.WithKeepAlive(2, config.KeepAlive.Timeout, func(cc *coapUdpClient.Conn) {
			serviceOpts.OnInactivityConnection(cc)
		}), options.WithTransmission(1, config.KeepAlive.Timeout, 2))
	}
	for _, o := range opts {
		udpOpts = append(udpOpts, o)
	}
	return &udpServer{
		coapServer: coapUdpServer.New(udpOpts...),
		listener:   listener,
	}, nil
}
