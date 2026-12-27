package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/stretchr/testify/require"
)

func mustDestinationPolicy(t *testing.T, cfg DestinationConfig) *destinationPolicy {
	p, err := newDestinationPolicy(cfg)
	require.NoError(t, err)
	return p
}

func TestDestinationConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     DestinationConfig
		wantErr bool
	}{
		{name: "empty", cfg: DestinationConfig{}},
		{name: "cidr and ip", cfg: DestinationConfig{AllowedNetworks: []string{"10.0.0.0/8", "fd00::/8", "127.0.0.1", "::1"}}},
		{name: "invalid", cfg: DestinationConfig{AllowedNetworks: []string{"10.0.0.0/8", "localhost"}}, wantErr: true},
		{name: "invalid prefix", cfg: DestinationConfig{AllowedNetworks: []string{"10.0.0.0/33"}}, wantErr: true},
		{name: "mapped prefix", cfg: DestinationConfig{AllowedNetworks: []string{"::ffff:10.0.0.0/104"}}},
		{name: "mapped prefix shorter than /96", cfg: DestinationConfig{AllowedNetworks: []string{"::ffff:0:0/80"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDestinationPolicyCheckAddr(t *testing.T) {
	defaultPolicy := mustDestinationPolicy(t, DestinationConfig{})
	allowPolicy := mustDestinationPolicy(t, DestinationConfig{AllowedNetworks: []string{"10.1.0.0/16", "127.0.0.1", "fd00::/8", "::ffff:192.168.1.0/120"}})
	tests := []struct {
		name    string
		policy  *destinationPolicy
		addr    string
		wantErr bool
	}{
		{name: "public ipv4", policy: defaultPolicy, addr: "8.8.8.8"},
		{name: "public ipv6", policy: defaultPolicy, addr: "2001:4860:4860::8888"},
		{name: "loopback", policy: defaultPolicy, addr: "127.0.0.1", wantErr: true},
		{name: "loopback range", policy: defaultPolicy, addr: "127.1.2.3", wantErr: true},
		{name: "loopback ipv6", policy: defaultPolicy, addr: "::1", wantErr: true},
		{name: "mapped loopback", policy: defaultPolicy, addr: "::ffff:127.0.0.1", wantErr: true},
		{name: "unspecified", policy: defaultPolicy, addr: "0.0.0.0", wantErr: true},
		{name: "unspecified ipv6", policy: defaultPolicy, addr: "::", wantErr: true},
		{name: "this network", policy: defaultPolicy, addr: "0.1.2.3", wantErr: true},
		{name: "private 10", policy: defaultPolicy, addr: "10.0.0.1", wantErr: true},
		{name: "private 172", policy: defaultPolicy, addr: "172.16.0.1", wantErr: true},
		{name: "private 192", policy: defaultPolicy, addr: "192.168.1.1", wantErr: true},
		{name: "unique local ipv6", policy: defaultPolicy, addr: "fd12::1", wantErr: true},
		{name: "link local metadata", policy: defaultPolicy, addr: "169.254.169.254", wantErr: true},
		{name: "link local ipv6", policy: defaultPolicy, addr: "fe80::1", wantErr: true},
		{name: "cgnat", policy: defaultPolicy, addr: "100.64.0.1", wantErr: true},
		{name: "multicast", policy: defaultPolicy, addr: "224.0.0.1", wantErr: true},
		{name: "broadcast", policy: defaultPolicy, addr: "255.255.255.255", wantErr: true},
		{name: "nat64 private", policy: defaultPolicy, addr: "64:ff9b::a00:1", wantErr: true},
		{name: "nat64 public", policy: defaultPolicy, addr: "64:ff9b::808:808"},
		{name: "6to4 loopback", policy: defaultPolicy, addr: "2002:7f00:1::1", wantErr: true},
		{name: "6to4 public", policy: defaultPolicy, addr: "2002:808:808::1", wantErr: true},
		{name: "allowed 6to4 network", policy: mustDestinationPolicy(t, DestinationConfig{AllowedNetworks: []string{"2002::/16"}}), addr: "2002:808:808::1"},
		{name: "teredo", policy: defaultPolicy, addr: "2001:0:4136:e378:8000:63bf:3fff:fdd2", wantErr: true},
		{name: "site-local", policy: defaultPolicy, addr: "fec0::1", wantErr: true},
		{name: "local-use nat64", policy: defaultPolicy, addr: "64:ff9b:1::a00:1", wantErr: true},
		{name: "ipv4-translated", policy: defaultPolicy, addr: "::ffff:0:a00:1", wantErr: true},
		{name: "benchmarking ipv6", policy: defaultPolicy, addr: "2001:2::1", wantErr: true},
		{name: "documentation ipv6", policy: defaultPolicy, addr: "3fff::1", wantErr: true},
		{name: "srv6 sid", policy: defaultPolicy, addr: "5f00::1", wantErr: true},
		{name: "dummy ipv6", policy: defaultPolicy, addr: "100:0:0:1::1", wantErr: true},
		{name: "allowed srv6 network", policy: mustDestinationPolicy(t, DestinationConfig{AllowedNetworks: []string{"5f00::/16"}}), addr: "5f00::1"},
		{name: "allowed network", policy: allowPolicy, addr: "10.1.2.3"},
		{name: "outside allowed network", policy: allowPolicy, addr: "10.2.0.1", wantErr: true},
		{name: "allowed single ip", policy: allowPolicy, addr: "127.0.0.1"},
		{name: "allowed single ip mapped", policy: allowPolicy, addr: "::ffff:127.0.0.1"},
		{name: "not allowed loopback ip", policy: allowPolicy, addr: "127.0.0.2", wantErr: true},
		{name: "allowed ipv6 network", policy: allowPolicy, addr: "fd00::1"},
		{name: "allowed mapped network", policy: allowPolicy, addr: "192.168.1.5"},
		{name: "allowed mapped network mapped address", policy: allowPolicy, addr: "::ffff:192.168.1.5"},
		{name: "outside allowed mapped network", policy: allowPolicy, addr: "192.168.2.5", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.policy.CheckAddr(netip.MustParseAddr(tt.addr))
			if tt.wantErr {
				require.ErrorIs(t, err, errDestinationNotAllowed)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDestinationPolicyCheckURL(t *testing.T) {
	defaultPolicy := mustDestinationPolicy(t, DestinationConfig{})
	httpPolicy := mustDestinationPolicy(t, DestinationConfig{AllowHTTP: true})
	tests := []struct {
		name    string
		policy  *destinationPolicy
		url     string
		wantErr bool
	}{
		{name: "https host", policy: defaultPolicy, url: "https://cloud.example.com/events"},
		{name: "https public ip", policy: defaultPolicy, url: "https://8.8.8.8:8443/events"},
		{name: "http not allowed", policy: defaultPolicy, url: "http://cloud.example.com/events", wantErr: true},
		{name: "http allowed", policy: httpPolicy, url: "http://cloud.example.com/events"},
		{name: "unsupported scheme", policy: httpPolicy, url: "ftp://cloud.example.com/events", wantErr: true},
		{name: "no scheme", policy: defaultPolicy, url: "cloud.example.com/events", wantErr: true},
		{name: "empty host", policy: defaultPolicy, url: "https:///events", wantErr: true},
		{name: "user info", policy: defaultPolicy, url: "https://user:pass@cloud.example.com/events", wantErr: true},
		{name: "loopback ip", policy: defaultPolicy, url: "https://127.0.0.1/events", wantErr: true},
		{name: "loopback ipv6", policy: defaultPolicy, url: "https://[::1]:8443/events", wantErr: true},
		{name: "metadata ip", policy: httpPolicy, url: "http://169.254.169.254/latest", wantErr: true},
		{name: "invalid url", policy: defaultPolicy, url: "https://exa mple.com/%zz", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.policy.CheckURL(tt.url)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func emitTestEvent(ctx context.Context, emit emitEventFunc, url string) (bool, error) {
	return emit(ctx, events.EventType_ResourceChanged, store.Subscription{
		ID:     "sub",
		URL:    url,
		Accept: []string{events.ContentType_JSON},
	}, func(context.Context) (uint64, error) { return 1, nil }, map[string]string{"a": "b"})
}

func TestEmitEventDestinationPolicy(t *testing.T) {
	var internalHits atomic.Int32
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		internalHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer internal.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/admin", http.StatusFound)
	}))
	defer redirect.Close()
	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("x", 10*maxErrorBodySize)))
	}))
	defer large.Close()
	localhostURL := func(s *httptest.Server) string {
		return strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	}

	ctx := context.Background()

	t.Run("default policy blocks loopback after resolution", func(t *testing.T) {
		policy := mustDestinationPolicy(t, DestinationConfig{AllowHTTP: true})
		emit := newEmitEventFunc(newEmitEventClient(nil, policy), time.Second, policy)
		// the host name passes the URL check, the resolved address is rejected when dialing
		require.NoError(t, policy.CheckURL(localhostURL(internal)))
		remove, err := emitTestEvent(ctx, emit, localhostURL(internal)+"/any")
		require.ErrorIs(t, err, errDestinationNotAllowed)
		require.False(t, remove)
		remove, err = emitTestEvent(ctx, emit, internal.URL+"/any")
		require.Error(t, err)
		require.False(t, remove)
		require.Equal(t, int32(0), internalHits.Load())
	})

	t.Run("http is rejected by default", func(t *testing.T) {
		policy := mustDestinationPolicy(t, DestinationConfig{AllowedNetworks: []string{"127.0.0.0/8", "::1/128"}})
		emit := newEmitEventFunc(newEmitEventClient(nil, policy), time.Second, policy)
		remove, err := emitTestEvent(ctx, emit, internal.URL+"/any")
		require.Error(t, err)
		require.False(t, remove)
		require.Equal(t, int32(0), internalHits.Load())
	})

	allowLoopback := mustDestinationPolicy(t, DestinationConfig{AllowHTTP: true, AllowedNetworks: []string{"127.0.0.0/8", "::1/128"}})
	emit := newEmitEventFunc(newEmitEventClient(nil, allowLoopback), time.Second, allowLoopback)

	t.Run("allowed network is delivered", func(t *testing.T) {
		remove, err := emitTestEvent(ctx, emit, localhostURL(internal)+"/events")
		require.NoError(t, err)
		require.False(t, remove)
		require.Equal(t, int32(1), internalHits.Load())
	})

	t.Run("redirect is not followed", func(t *testing.T) {
		hits := internalHits.Load()
		_, err := emitTestEvent(ctx, emit, redirect.URL+"/events")
		require.Error(t, err)
		require.Contains(t, err.Error(), "302")
		require.Equal(t, hits, internalHits.Load())
	})

	t.Run("error body is limited", func(t *testing.T) {
		_, err := emitTestEvent(ctx, emit, large.URL+"/events")
		require.Error(t, err)
		require.Less(t, len(err.Error()), 2*maxErrorBodySize)
	})
}
