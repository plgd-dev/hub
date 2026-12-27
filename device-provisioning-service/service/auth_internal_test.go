package service

import (
	"crypto/x509"
	"testing"

	"github.com/stretchr/testify/require"
)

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
