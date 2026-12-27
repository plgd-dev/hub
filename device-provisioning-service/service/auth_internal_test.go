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
	peer := &VerifiedPeer{Chains: [][]*x509.Certificate{{device.cert, root.cert}}, GroupIDs: []string{"group"}}

	c := cache.NewCache[[sha256.Size]byte, *VerifiedPeer]()
	presented := [][]byte{device.cert.Raw, root.cert.Raw}
	c.LoadOrStore(chainsCacheKey(presented), cache.NewElement(peer, time.Now().Add(time.Minute), nil))
	// entry stored under the key of another certificate must not be returned for it
	c.LoadOrStore(chainsCacheKey([][]byte{otherDevice.cert.Raw}), cache.NewElement(peer, time.Now().Add(time.Minute), nil))

	require.Equal(t, peer, loadVerifiedPeer(c, presented))
	require.Nil(t, loadVerifiedPeer(c, [][]byte{otherDevice.cert.Raw}))
	require.Nil(t, loadVerifiedPeer(c, [][]byte{root.cert.Raw}))
	require.Nil(t, loadVerifiedPeer(c, nil))
	// the same leaf certificate presented with other certificates has another key
	require.Nil(t, loadVerifiedPeer(c, [][]byte{device.cert.Raw}))
	require.NotEqual(t, chainsCacheKey(presented), chainsCacheKey([][]byte{device.cert.Raw}))
	require.NotEqual(t, chainsCacheKey([][]byte{device.cert.Raw, root.cert.Raw}), chainsCacheKey([][]byte{append(append([]byte{}, device.cert.Raw...), root.cert.Raw...)}))
}

func TestAppendChains(t *testing.T) {
	root := newTestCert(t, "root", true, nil)
	otherRoot := newTestCert(t, "otherRoot", true, nil)
	intermediate := newTestCert(t, "intermediate", true, &root)
	device := newTestCert(t, "device", false, &intermediate)
	crossIntermediate := crossCertificate(t, intermediate, otherRoot)
	chain1 := []*x509.Certificate{device.cert, intermediate.cert, root.cert}
	chain2 := []*x509.Certificate{device.cert, crossIntermediate, otherRoot.cert}

	// the chains verified by the trust configurations of several enrollment groups are collected without duplicates
	var list [][]*x509.Certificate
	list = appendChains(list, [][]*x509.Certificate{chain1})
	list = appendChains(list, [][]*x509.Certificate{chain2, chain1})
	list = appendChains(list, [][]*x509.Certificate{{device.cert, intermediate.cert, root.cert}})
	require.Equal(t, [][]*x509.Certificate{chain1, chain2}, list)
}
