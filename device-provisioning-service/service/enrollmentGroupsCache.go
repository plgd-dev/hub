package service

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
	"github.com/plgd-dev/hub/v2/device-provisioning-service/store"
	"github.com/plgd-dev/hub/v2/device-provisioning-service/store/mongodb"
	"github.com/plgd-dev/hub/v2/pkg/log"
	"google.golang.org/protobuf/proto"
)

type EnrollmentGroup struct {
	*pb.EnrollmentGroup
	AttestationMechanismX509CertificateChain []*x509.Certificate
	expireAt                                 atomic.Pointer[time.Time]
	// fileReferenceErr is set if a file reference of the group (other than the attestation certificate chain) is not
	// allowed: the group takes part in the verification and the selection, but a device is not provisioned by it
	fileReferenceErr error
}

type enrollmentGroupsElement = sync.Map // map[EnrollmentGroup.Id]*EnrollmentGroup

type EnrollmentGroupsCache struct {
	ctx        context.Context
	cancel     context.CancelFunc
	cache      sync.Map // map[issuerName]*enrollmentGroupsElement
	cacheByID  sync.Map // map[id]*EnrollmentGroup
	store      *mongodb.Store
	expiration time.Duration
	wg         sync.WaitGroup
	fileRefs   FileReferenceAllowlist
}

func NewEnrollmentGroupsCache(ctx context.Context, expiration time.Duration, store *mongodb.Store, fileRefs FileReferenceAllowlist, logger log.Logger) *EnrollmentGroupsCache {
	ctx, cancel := context.WithCancel(ctx)
	eg := EnrollmentGroupsCache{
		store:      store,
		expiration: expiration,
		ctx:        ctx,
		cancel:     cancel,
		fileRefs:   fileRefs,
	}
	eg.wg.Add(1)
	go func() {
		defer eg.wg.Done()
		err := eg.watch()
		if err != nil {
			logger.Warnf("cannot watch for DB changes in enrollment groups: %v", err)
		}
	}()
	return &eg
}

func (c *EnrollmentGroupsCache) storeEnrollmentGroup(issuerName string, g *EnrollmentGroup) bool {
	v, _ := c.cache.LoadOrStore(issuerName, new(enrollmentGroupsElement))
	e, ok := v.(*enrollmentGroupsElement)
	if !ok {
		return false
	}
	val, ok := e.LoadOrStore(g.GetId(), g)
	c.cacheByID.Store(g.GetId(), val)
	return !ok
}

func (c *EnrollmentGroupsCache) removeByID(id string) {
	// try to remove from cacheByID
	val, ok := c.cacheByID.LoadAndDelete(id)
	if !ok {
		return
	}
	// try to remove from cache
	g, ok := val.(*EnrollmentGroup)
	if !ok {
		return
	}
	certName := g.GetAttestationMechanism().GetX509().GetLeadCertificateName()
	element, ok := c.cache.Load(certName)
	if !ok {
		return
	}
	e, ok := element.(*enrollmentGroupsElement)
	if !ok {
		c.cache.Delete(certName)
		return
	}
	e.Delete(id)
}

func (c *EnrollmentGroupsCache) watch() error {
	iter, err := c.store.WatchEnrollmentGroups(c.ctx)
	if err != nil {
		return err
	}
	for {
		_, id, ok := iter.Next(c.ctx)
		if !ok {
			break
		}
		c.removeByID(id)
	}
	err = iter.Err()
	errClose := iter.Close()
	if err == nil {
		err = errClose
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func (c *EnrollmentGroupsCache) Close() {
	c.cancel()
	c.wg.Wait()
}

func (c *EnrollmentGroupsCache) newEnrollmentGroup(g *pb.EnrollmentGroup) (*EnrollmentGroup, error) {
	// the attestation certificate chain of a file that is not allowed is not read, the group cannot verify a device
	if err := c.fileRefs.CheckEnrollmentGroupAttestation(g); err != nil {
		return nil, err
	}
	// a group with another file reference that is not allowed stays a candidate, so a less specific group (e.g. of
	// another owner) is not selected instead of it
	fileReferenceErr := c.fileRefs.CheckEnrollmentGroup(g)
	var attestationMechanismX509CertificateChain []*x509.Certificate
	if g.GetAttestationMechanism().GetX509().GetCertificateChain() != "" {
		var err error
		attestationMechanismX509CertificateChain, err = g.GetAttestationMechanism().GetX509().ResolveCertificateChain()
		if err != nil {
			return nil, fmt.Errorf("cannot parse AttestationMechanism.X509.CertificateChain: %w", err)
		}
	}
	return &EnrollmentGroup{
		EnrollmentGroup:                          g,
		AttestationMechanismX509CertificateChain: attestationMechanismX509CertificateChain,
		fileReferenceErr:                         fileReferenceErr,
	}, nil
}

func (c *EnrollmentGroupsCache) iterateOverGroups(ctx context.Context, iter store.EnrollmentGroupIter, onEnrollmentGroup func(g *EnrollmentGroup) bool) error {
	for {
		var g pb.EnrollmentGroup
		if !iter.Next(ctx, &g) {
			break
		}
		eg, err := c.newEnrollmentGroup(&g)
		if err != nil {
			log.Errorf("cannot load enrollment group %v: %v", g.GetId(), err)
			continue
		}
		eg.expireAt.Store(new(time.Now().Add(c.expiration)))
		c.storeEnrollmentGroup(g.GetAttestationMechanism().GetX509().GetLeadCertificateName(), eg)
		// every loaded group is passed, also a group that another request stored meanwhile
		if !onEnrollmentGroup(eg) {
			break
		}
	}
	return iter.Err()
}

// GetEnrollmentGroupsByIssuerNames loads the enrollment groups of all owners for the issuer names from the database.
// The groups are not taken from the cache: the verification of a device needs all candidate groups.
func (c *EnrollmentGroupsCache) GetEnrollmentGroupsByIssuerNames(ctx context.Context, issuerNames []string, onEnrollmentGroup func(g *EnrollmentGroup) bool) error {
	return c.store.LoadEnrollmentGroups(ctx, "", &pb.GetEnrollmentGroupsRequest{
		AttestationMechanismX509CertificateNames: issuerNames,
	}, func(ctx context.Context, iter store.EnrollmentGroupIter) (err error) {
		return c.iterateOverGroups(ctx, iter, onEnrollmentGroup)
	})
}

func compareEnrollmentGroupLeafCertificate(cert *x509.Certificate, g *EnrollmentGroup) bool {
	if len(g.AttestationMechanismX509CertificateChain) == 0 {
		return false
	}

	return cert.CheckSignatureFrom(g.AttestationMechanismX509CertificateChain[0]) == nil
}

func issuerNamesOfChains(chains [][]*x509.Certificate) []string {
	issuerNames := make([]string, 0, 4)
	for _, chain := range chains {
		for _, cert := range chain {
			if !slices.Contains(issuerNames, cert.Issuer.CommonName) {
				issuerNames = append(issuerNames, cert.Issuer.CommonName)
			}
		}
	}
	return issuerNames
}

// enrollmentGroupMatch is a group that matches a certificate at the depth in its chain.
type enrollmentGroupMatch struct {
	group *EnrollmentGroup
	depth int
}

// matchEnrollmentGroups returns the groups whose lead certificate name and leaf certificate match a certificate of the
// chains, with the depth of the certificate in its chain.
func matchEnrollmentGroups(chains [][]*x509.Certificate, groups []*EnrollmentGroup) []enrollmentGroupMatch {
	var matches []enrollmentGroupMatch
	for _, chain := range chains {
		for depth, cert := range chain {
			for _, g := range groups {
				if g.GetAttestationMechanism().GetX509().GetLeadCertificateName() == cert.Issuer.CommonName &&
					compareEnrollmentGroupLeafCertificate(cert, g) {
					matches = append(matches, enrollmentGroupMatch{group: g, depth: depth})
				}
			}
		}
	}
	return matches
}

func (m enrollmentGroupMatch) isMoreSpecific(selected *enrollmentGroupMatch) bool {
	return selected == nil || m.depth < selected.depth ||
		(m.depth == selected.depth && m.group.GetId() < selected.group.GetId())
}

// selectEnrollmentGroup returns the enrollment group whose certificate signed the most specific
// certificate of the chains. If the chains match enrollment groups of more than one owner, the device
// cannot be assigned to an owner and an error is returned. Among several matching enrollment groups
// of one owner, the most specific one (over all chains) is selected, and for equally specific groups the group with
// the lowest ID, so the result depends neither on the order of the groups nor on the order of the chains.
// Only a group whose trust configuration verified the device certificate (verifiedGroupIDs) is selected, all
// matching groups (also of the presented certificates) are used to detect a conflict of owners. If the selected group has a file reference that is not
// allowed, an error is returned: a less specific group is not used instead of it.
func selectEnrollmentGroup(chains [][]*x509.Certificate, presented []*x509.Certificate, groups []*EnrollmentGroup, verifiedGroupIDs []string) (*EnrollmentGroup, bool, error) {
	var selected *enrollmentGroupMatch
	matchedGroups := make(map[string][]string) // owner -> group IDs
	addMatchedGroup := func(g *EnrollmentGroup) {
		if !slices.Contains(matchedGroups[g.GetOwner()], g.GetId()) {
			matchedGroups[g.GetOwner()] = append(matchedGroups[g.GetOwner()], g.GetId())
		}
	}
	for _, m := range matchEnrollmentGroups(chains, groups) {
		addMatchedGroup(m.group)
		if slices.Contains(verifiedGroupIDs, m.group.GetId()) && m.isMoreSpecific(selected) {
			selected = &m
		}
	}
	// the presented certificates that are not in a verified chain (e.g. an expired cross-signed intermediate
	// certificate) are used only to detect a conflict of owners
	for _, m := range matchEnrollmentGroups([][]*x509.Certificate{presented}, groups) {
		addMatchedGroup(m.group)
	}
	if len(matchedGroups) > 1 {
		log.Warnf("certificate chain matches enrollment groups of several owners %v, the device cannot be provisioned until the conflict is resolved", matchedGroups)
		return nil, false, errors.New("certificate chain matches enrollment groups of several owners")
	}
	if selected == nil {
		return nil, false, nil
	}
	if selected.group.fileReferenceErr != nil {
		// the details are not reported to the device
		log.Warnf("the device cannot be provisioned by enrollment group %v: %v", selected.group.GetId(), selected.group.fileReferenceErr)
		return nil, false, errEnrollmentGroupNotUsable
	}
	return selected.group, true, nil
}

// errEnrollmentGroupNotUsable is reported to the device when an enrollment group cannot be used, the details are logged.
var errEnrollmentGroupNotUsable = errors.New("enrollment group cannot be selected")

// GetEnrollmentGroup finds the enrollment group for the verified device. The enrollment groups are loaded from the
// database, so all candidates of all owners are considered. If a candidate group (its lead certificate name is the
// issuer of a certificate of the chains) cannot be loaded (e.g. its attestation certificate chain is a file that is
// not allowed or cannot be read), an error is returned: the group cannot be compared with the chains, so another group
// could be selected instead of it.
func (c *EnrollmentGroupsCache) GetEnrollmentGroup(ctx context.Context, peer *VerifiedPeer) (*EnrollmentGroup, bool, error) {
	if peer == nil {
		return nil, false, nil
	}
	// the candidates of the presented certificates and of the chains verified at the connection
	issuerNames := issuerNamesOfChains(peer.Chains)
	for _, name := range peer.IssuerNames {
		if !slices.Contains(issuerNames, name) {
			issuerNames = append(issuerNames, name)
		}
	}
	if len(issuerNames) == 0 {
		return nil, false, nil
	}
	// the groups are loaded again and every loaded group verifies the presented certificates by its current trust
	// configuration: a group changed after the verification of the connection (e.g. the acceptance of expired
	// certificates was disabled) is not used with the earlier result, and a group added after it (e.g. a more specific
	// group of the owner) is considered. Only the chains verified by the current groups are used (e.g. a group removed
	// after the verification of the connection is not considered). The issuers of the chains verified by the current
	// groups are candidates too, so their groups are loaded until no new issuer is found.
	var cands candidateGroups
	queried := make([]string, 0, len(issuerNames))
	for round := 0; len(issuerNames) > 0; round++ {
		if round == maxCandidateRounds {
			log.Warnf("the device cannot be provisioned: the candidate enrollment groups of issuers %v are not loaded", issuerNames)
			return nil, false, errEnrollmentGroupNotUsable
		}
		loaded, err := c.loadCandidateGroups(ctx, issuerNames)
		if err != nil {
			return nil, false, err
		}
		queried = append(queried, issuerNames...)
		if err = cands.add(peer.Certificates, loaded); err != nil {
			return nil, false, err
		}
		issuerNames = slices.DeleteFunc(issuerNamesOfChains(cands.chains), func(name string) bool {
			return slices.Contains(queried, name)
		})
	}
	return selectEnrollmentGroup(cands.chains, peer.Certificates, cands.groups, cands.verifiedGroupIDs)
}

// candidateGroups are the loaded candidate enrollment groups and the chains verified by them.
type candidateGroups struct {
	groups           []*EnrollmentGroup
	chains           [][]*x509.Certificate
	verifiedGroupIDs []string
}

// add verifies the certificates by the newly loaded groups. A group loaded again must be the same: the selection is
// not based on two versions of it.
func (c *candidateGroups) add(certificates []*x509.Certificate, loaded []*EnrollmentGroup) error {
	for _, g := range loaded {
		if i := slices.IndexFunc(c.groups, func(l *EnrollmentGroup) bool { return l.GetId() == g.GetId() }); i >= 0 {
			if !sameEnrollmentGroup(c.groups[i], g) {
				log.Warnf("the device cannot be provisioned: enrollment group %v was changed during the selection", g.GetId())
				return errEnrollmentGroupNotUsable
			}
			continue
		}
		c.groups = append(c.groups, g)
		verified, err := verifyByEnrollmentGroup(certificates, g)
		if err != nil {
			continue
		}
		c.verifiedGroupIDs = append(c.verifiedGroupIDs, g.GetId())
		c.chains = appendChains(c.chains, verified)
	}
	return nil
}

// sameEnrollmentGroup reports whether a group loaded again is the same: the file of the attestation certificate chain
// can change while its reference stays the same.
func sameEnrollmentGroup(a, b *EnrollmentGroup) bool {
	return proto.Equal(a.EnrollmentGroup, b.EnrollmentGroup) &&
		slices.EqualFunc(a.AttestationMechanismX509CertificateChain, b.AttestationMechanismX509CertificateChain, func(x, y *x509.Certificate) bool {
			return x.Equal(y)
		})
}

// maxCandidateRounds limits the loading of the candidate enrollment groups of the issuers found by the verification.
const maxCandidateRounds = 8

// loadCandidateGroups loads the enrollment groups of all owners whose lead certificate name is one of the issuer names.
// A candidate group that cannot be loaded cannot be compared with the chains: it could be more specific than the
// selected group or belong to another owner, so an error is returned.
func (c *EnrollmentGroupsCache) loadCandidateGroups(ctx context.Context, issuerNames []string) ([]*EnrollmentGroup, error) {
	var groups []*EnrollmentGroup
	var loadErr error
	err := c.store.LoadEnrollmentGroups(ctx, "", &pb.GetEnrollmentGroupsRequest{
		AttestationMechanismX509CertificateNames: issuerNames,
	}, func(ctx context.Context, iter store.EnrollmentGroupIter) error {
		for {
			var g pb.EnrollmentGroup
			if !iter.Next(ctx, &g) {
				break
			}
			// e.g. the attestation certificate chain is a file that is not allowed or it cannot be read
			eg, err := c.newEnrollmentGroup(&g)
			if err != nil {
				if loadErr == nil {
					loadErr = fmt.Errorf("enrollment group %v: %w", g.GetId(), err)
				}
				continue
			}
			groups = append(groups, eg)
		}
		return iter.Err()
	})
	if err != nil {
		log.Warnf("cannot load the enrollment groups: %v", err)
		return nil, errEnrollmentGroupNotUsable
	}
	if loadErr != nil {
		log.Warnf("the device cannot be provisioned until the enrollment group can be loaded: %v", loadErr)
		return nil, errEnrollmentGroupNotUsable
	}
	return groups, nil
}

func (c *EnrollmentGroupsCache) CheckExpirations(t time.Time) {
	c.cache.Range(func(issuerName, element any) bool {
		e, ok := element.(*enrollmentGroupsElement)
		if !ok {
			c.cache.Delete(issuerName)
			return true
		}
		wantToDelete := true
		e.Range(func(id, enrollmentGroup any) bool {
			g, ok := enrollmentGroup.(*EnrollmentGroup)
			if !ok {
				e.Delete(id)
				return true
			}
			if t.After(loadTime(&g.expireAt)) {
				e.Delete(id)
				c.cacheByID.Delete(id)
			} else {
				wantToDelete = false
			}
			return true
		})
		if wantToDelete {
			c.cache.Delete(issuerName)
		}
		return true
	})
}
