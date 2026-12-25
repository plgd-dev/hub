package grpc

import (
	"errors"
	"testing"

	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
	"github.com/stretchr/testify/require"
)

func TestValidateUpdateFileReferences(t *testing.T) {
	refs := []pb.FileReference{{Field: "preSharedKey", Path: "/secrets/psk"}}
	allowOnly := func(allowedID string) FileReferenceCheck {
		return func(id string, _ []pb.FileReference) error {
			if id == allowedID {
				return nil
			}
			return errors.New("not allowed")
		}
	}

	// no references are always valid
	require.NoError(t, NewDeviceProvisionServiceServer(nil, "").validateUpdateFileReferences("id", nil))
	// without a check, file references are rejected
	require.Error(t, NewDeviceProvisionServiceServer(nil, "").validateUpdateFileReferences("id", refs))
	// references set by the configuration for the same record are allowed
	d := NewDeviceProvisionServiceServer(nil, "", WithFileReferenceCheck(allowOnly("id")))
	require.NoError(t, d.validateUpdateFileReferences("id", refs))
	// but not for another record
	require.Error(t, d.validateUpdateFileReferences("other", refs))
}
