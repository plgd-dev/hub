package service

import (
	"crypto/sha256"
	"crypto/x509"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/pkg/cache"
	"github.com/stretchr/testify/require"
)

func TestLoadVerifiedChains(t *testing.T) {
	root := newTestCert(t, "root", true, nil)
	device := newTestCert(t, "device", false, &root)
	otherDevice := newTestCert(t, "otherDevice", false, &root)
	chains := [][]*x509.Certificate{{device.cert, root.cert}}

	c := cache.NewCache[[sha256.Size]byte, [][]*x509.Certificate]()
	c.LoadOrStore(chainsCacheKey(device.cert.Raw), cache.NewElement(chains, time.Now().Add(time.Minute), nil))
	// entry stored under the key of another certificate must not be returned for it
	c.LoadOrStore(chainsCacheKey(otherDevice.cert.Raw), cache.NewElement(chains, time.Now().Add(time.Minute), nil))

	require.Equal(t, chains, loadVerifiedChains(c, device.cert.Raw))
	require.Nil(t, loadVerifiedChains(c, otherDevice.cert.Raw))
	require.Nil(t, loadVerifiedChains(c, root.cert.Raw))
	require.NotEqual(t, chainsCacheKey(device.cert.Raw), chainsCacheKey(otherDevice.cert.Raw))
}
