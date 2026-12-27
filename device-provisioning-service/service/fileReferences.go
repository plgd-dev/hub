package service

import (
	"fmt"
	"strings"

	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
)

type fileReferenceRecordKind int

const (
	fileReferenceEnrollmentGroup fileReferenceRecordKind = iota
	fileReferenceHub
)

// fileReferenceRecord identifies a pre-configured record: enrollment groups and hubs are separate record types,
// so a grant of one record type does not apply to a record of the other type with the same ID.
type fileReferenceRecord struct {
	kind  fileReferenceRecordKind
	owner string
	id    string
}

// FileReferenceAllowlist contains the file paths that the service configuration sets for the fields of the
// pre-configured enrollment groups and hubs.
//
// Records created or updated through the API carry their data inline (data: URIs).
// A file path in a stored record is read only when the configuration file sets it for the same field of that record
// (record type, owner and ID).
type FileReferenceAllowlist map[fileReferenceRecord]map[pb.FileReference]struct{}

func (a FileReferenceAllowlist) add(record fileReferenceRecord, refs []pb.FileReference) {
	if len(refs) == 0 {
		return
	}
	allowed, ok := a[record]
	if !ok {
		allowed = make(map[pb.FileReference]struct{}, len(refs))
		a[record] = allowed
	}
	for _, r := range refs {
		allowed[r] = struct{}{}
	}
}

// NewFileReferenceAllowlist collects the file paths of the pre-configured enrollment groups and their hubs.
// An error is returned if a pre-configured enrollment group cannot be converted, the service must not start with
// an incomplete allowlist.
func NewFileReferenceAllowlist(groups EnrollmentGroups) (FileReferenceAllowlist, error) {
	a := make(FileReferenceAllowlist)
	for _, g := range groups {
		eg, hubs, err := g.ToProto()
		if err != nil {
			return nil, fmt.Errorf("enrollment group(%v): %w", g.ID, err)
		}
		a.add(fileReferenceRecord{kind: fileReferenceEnrollmentGroup, owner: eg.GetOwner(), id: eg.GetId()}, eg.FileReferences())
		for _, h := range hubs {
			a.add(fileReferenceRecord{kind: fileReferenceHub, owner: h.GetOwner(), id: h.GetId()}, h.FileReferences())
		}
	}
	return a, nil
}

func (a FileReferenceAllowlist) check(record fileReferenceRecord, refs []pb.FileReference) error {
	allowed := a[record]
	var fields []string
	for _, r := range refs {
		if _, ok := allowed[r]; !ok {
			fields = append(fields, r.Field)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return fmt.Errorf("%v - file paths are supported only for records from the configuration file, use data URIs (data:...)", strings.Join(fields, ","))
}

// CheckEnrollmentGroup returns an error if a file reference of the enrollment group is not set by the service
// configuration for the enrollment group.
func (a FileReferenceAllowlist) CheckEnrollmentGroup(g *pb.EnrollmentGroup) error {
	return a.check(fileReferenceRecord{kind: fileReferenceEnrollmentGroup, owner: g.GetOwner(), id: g.GetId()}, g.FileReferences())
}

// CheckEnrollmentGroupAttestation returns an error if the attestation certificate chain of the enrollment group is a
// file reference that is not set by the service configuration for the enrollment group.
func (a FileReferenceAllowlist) CheckEnrollmentGroupAttestation(g *pb.EnrollmentGroup) error {
	var refs []pb.FileReference
	for _, r := range g.FileReferences() {
		if r.Field == pb.FileReferenceFieldAttestationCertificateChain {
			refs = append(refs, r)
		}
	}
	return a.check(fileReferenceRecord{kind: fileReferenceEnrollmentGroup, owner: g.GetOwner(), id: g.GetId()}, refs)
}

// CheckHub returns an error if a file reference of the hub is not set by the service configuration for the hub.
func (a FileReferenceAllowlist) CheckHub(h *pb.Hub) error {
	return a.check(fileReferenceRecord{kind: fileReferenceHub, owner: h.GetOwner(), id: h.GetId()}, h.FileReferences())
}
