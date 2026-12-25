package grpc

import (
	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
	"github.com/plgd-dev/hub/v2/device-provisioning-service/store"
)

// FileReferenceCheck returns nil if the file references of the record with the ID are allowed.
type FileReferenceCheck func(id string, refs []pb.FileReference) error

type DeviceProvisionServiceServer struct {
	store        store.Store
	ownerClaim   string
	fileRefCheck FileReferenceCheck

	pb.UnimplementedDeviceProvisionServiceServer
}

type Option func(*DeviceProvisionServiceServer)

// WithFileReferenceCheck allows updates of records that keep the file references set for them by the service
// configuration. Without it, updates with file references are rejected.
func WithFileReferenceCheck(check FileReferenceCheck) Option {
	return func(d *DeviceProvisionServiceServer) {
		d.fileRefCheck = check
	}
}

func NewDeviceProvisionServiceServer(store store.Store, ownerClaim string, opts ...Option) *DeviceProvisionServiceServer {
	d := &DeviceProvisionServiceServer{
		store:      store,
		ownerClaim: ownerClaim,
	}
	for _, o := range opts {
		o(d)
	}
	return d
}

// validateUpdateFileReferences rejects file references in an update, unless the service configuration sets
// them for the updated record.
func (d *DeviceProvisionServiceServer) validateUpdateFileReferences(id string, refs []pb.FileReference) error {
	if len(refs) > 0 && d.fileRefCheck != nil && d.fileRefCheck(id, refs) == nil {
		return nil
	}
	return pb.ValidateNoFileReferences(refs)
}
