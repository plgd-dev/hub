package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	schemeHTTPS = "https"
	schemeHTTP  = "http"
)

var errDestinationNotAllowed = errors.New("destination is not allowed")

// Address ranges that are not covered by the netip.Addr helpers but must not be
// reachable by default, because they are reserved or usually route to internal
// infrastructure.
var deniedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this" network
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space (carrier-grade NAT)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation (TEST-NET-1)
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation (TEST-NET-2)
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation (TEST-NET-3)
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, includes broadcast
	netip.MustParsePrefix("::/96"),           // IPv4-compatible IPv6 (deprecated)
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("100:0:0:1::/64"),  // dummy prefix
	netip.MustParsePrefix("2001::/32"),       // Teredo tunneling
	netip.MustParsePrefix("fec0::/10"),       // site-local (deprecated)
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use IPv4/IPv6 translation
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2001:2::/48"),     // benchmarking
	netip.MustParsePrefix("3fff::/20"),       // documentation
	netip.MustParsePrefix("5f00::/16"),       // segment routing (SRv6) SIDs
}

// IPv6 prefixes that embed an IPv4 address; the embedded address is checked too.
var (
	nat64Prefix  = netip.MustParsePrefix("64:ff9b::/96")
	sixToFourPfx = netip.MustParsePrefix("2002::/16")
)

// destinationPolicy decides whether events may be delivered to an events URL.
type destinationPolicy struct {
	allowHTTP       bool
	allowedNetworks []netip.Prefix
}

func newDestinationPolicy(cfg DestinationConfig) (*destinationPolicy, error) {
	allowed, err := cfg.parseAllowedNetworks()
	if err != nil {
		return nil, err
	}
	return &destinationPolicy{
		allowHTTP:       cfg.AllowHTTP,
		allowedNetworks: allowed,
	}, nil
}

// CheckURL validates the scheme and the host of an events URL. A host given as
// an IP address is checked against the address policy; host names are checked
// when the connection is made, after they are resolved.
func (p *destinationPolicy) CheckURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	switch strings.ToLower(u.Scheme) {
	case schemeHTTPS:
	case schemeHTTP:
		if !p.allowHTTP {
			return fmt.Errorf("scheme '%v' is not allowed, use '%v'", u.Scheme, schemeHTTPS)
		}
	default:
		return fmt.Errorf("scheme '%v' is not supported", u.Scheme)
	}
	if u.User != nil {
		return errors.New("user info is not allowed")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("host is empty")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return p.CheckAddr(ip)
	}
	return nil
}

// CheckAddr returns an error when the address must not be contacted.
func (p *destinationPolicy) CheckAddr(ip netip.Addr) error {
	ip = ip.Unmap().WithZone("")
	for _, n := range p.allowedNetworks {
		if n.Contains(ip) {
			return nil
		}
	}
	if isDeniedAddr(ip) {
		return fmt.Errorf("%w: %v", errDestinationNotAllowed, ip)
	}
	return nil
}

func isDeniedAddr(ip netip.Addr) bool {
	if !ip.IsValid() ||
		ip.IsUnspecified() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		!ip.IsGlobalUnicast() {
		return true
	}
	for _, p := range deniedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	if embedded, ok := embeddedIPv4(ip); ok {
		return isDeniedAddr(embedded)
	}
	return false
}

func embeddedIPv4(ip netip.Addr) (netip.Addr, bool) {
	if !ip.Is6() {
		return netip.Addr{}, false
	}
	b := ip.As16()
	switch {
	case nat64Prefix.Contains(ip):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case sixToFourPfx.Contains(ip):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return netip.Addr{}, false
}

// control is used as net.Dialer.Control: it runs after the host name is
// resolved, for each address that is dialed, so that a host name cannot point
// to a forbidden address (including after a DNS change).
func (p *destinationPolicy) control(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("cannot parse dialed address %v: %w", address, err)
	}
	return p.CheckAddr(addrPort.Addr())
}

// DialContext returns a dial function that enforces the policy on each connection.
func (p *destinationPolicy) DialContext(timeout, keepAlive time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{
		Timeout:   timeout,
		KeepAlive: keepAlive,
		Control:   p.control,
	}
	return d.DialContext
}
