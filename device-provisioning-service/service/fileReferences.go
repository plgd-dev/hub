package service

import (
	"fmt"
	"strings"

	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
)

// FileReferenceAllowlist contains the file paths that the service configuration sets
// for the pre-configured enrollment groups and hubs, by record ID.
//
// Records created or updated through the API carry their data inline (data: URIs).
// A file path in a stored record is read only when the configuration file sets it for that record.
type FileReferenceAllowlist map[string]map[string]struct{}

func (a FileReferenceAllowlist) add(id string, refs []pb.FileReference) {
	if len(refs) == 0 {
		return
	}
	paths, ok := a[id]
	if !ok {
		paths = make(map[string]struct{}, len(refs))
		a[id] = paths
	}
	for _, r := range refs {
		paths[r.Path] = struct{}{}
	}
}

// NewFileReferenceAllowlist collects the file paths of the pre-configured enrollment groups and their hubs.
func NewFileReferenceAllowlist(groups EnrollmentGroups) FileReferenceAllowlist {
	a := make(FileReferenceAllowlist)
	for _, g := range groups {
		eg, hubs, err := g.ToProto()
		if err != nil {
			continue
		}
		a.add(eg.GetId(), eg.FileReferences())
		for _, h := range hubs {
			a.add(h.GetId(), h.FileReferences())
		}
	}
	return a
}

// Check returns an error if a reference of the record is not set by the service configuration.
func (a FileReferenceAllowlist) Check(id string, refs []pb.FileReference) error {
	allowed := a[id]
	var fields []string
	for _, r := range refs {
		if _, ok := allowed[r.Path]; !ok {
			fields = append(fields, r.Field)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return fmt.Errorf("%v - file paths are supported only for records from the configuration file, use data URIs (data:...)", strings.Join(fields, ","))
}
