package service

import (
	"testing"

	"github.com/plgd-dev/hub/v2/device-provisioning-service/pb"
	"github.com/stretchr/testify/require"
)

func TestLinkedHubsKey(t *testing.T) {
	newGroup := func(owner string, hubIDs ...string) *EnrollmentGroup {
		return &EnrollmentGroup{EnrollmentGroup: &pb.EnrollmentGroup{Id: "id", Owner: owner, HubIds: hubIDs}}
	}
	key := linkedHubsKey(newGroup("owner", "hub1"))
	require.Equal(t, key, linkedHubsKey(newGroup("owner", "hub1")))
	// the hubs of a changed group are not taken from the cache
	require.NotEqual(t, key, linkedHubsKey(newGroup("owner", "hub2")))
	require.NotEqual(t, key, linkedHubsKey(newGroup("owner", "hub1", "hub2")))
	require.NotEqual(t, key, linkedHubsKey(newGroup("owner2", "hub1")))
}
