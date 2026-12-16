package coapconv_test

import (
	"strings"
	"testing"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/hub/v2/coap-gateway/coapconv"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"github.com/plgd-dev/hub/v2/resource-aggregate/events"
	"github.com/stretchr/testify/require"
)

const testInterface = "oic.if.baseline"

func requireInterfaceQuery(t *testing.T, req *pool.Message) {
	t.Helper()
	queries, err := req.Queries()
	require.NoError(t, err)
	require.Contains(t, queries, "if="+testInterface)
}

func TestNewCoapResourceRequests(t *testing.T) {
	messagePool := pool.New(0, 0)
	resourceID := commands.NewResourceID("deviceID", "/light/1")

	retrieve, err := coapconv.NewCoapResourceRetrieveRequest(t.Context(), messagePool, &events.ResourceRetrievePending{
		ResourceId:        resourceID,
		ResourceInterface: testInterface,
		Etag:              [][]byte{[]byte("etag")},
	})
	require.NoError(t, err)
	require.Equal(t, codes.GET, retrieve.Code())
	requireInterfaceQuery(t, retrieve)
	etag, err := retrieve.ETag()
	require.NoError(t, err)
	require.Equal(t, []byte("etag"), etag)

	del, err := coapconv.NewCoapResourceDeleteRequest(t.Context(), messagePool, &events.ResourceDeletePending{
		ResourceId:        resourceID,
		ResourceInterface: testInterface,
	})
	require.NoError(t, err)
	require.Equal(t, codes.DELETE, del.Code())
	requireInterfaceQuery(t, del)

	update, err := coapconv.NewCoapResourceUpdateRequest(t.Context(), messagePool, &events.ResourceUpdatePending{
		ResourceId:        resourceID,
		ResourceInterface: testInterface,
		Content: &commands.Content{
			ContentType: message.AppOcfCbor.String(),
			Data:        []byte{0xa0},
		},
	})
	require.NoError(t, err)
	require.Equal(t, codes.POST, update.Code())
	requireInterfaceQuery(t, update)
}

func TestNewCoapResourceRequestsInvalid(t *testing.T) {
	messagePool := pool.New(0, 0)
	// a URI path segment cannot be longer than 255 bytes
	resourceID := commands.NewResourceID("deviceID", "/"+strings.Repeat("a", 300))
	content := &commands.Content{ContentType: message.AppOcfCbor.String()}

	_, err := coapconv.NewCoapResourceRetrieveRequest(t.Context(), messagePool, &events.ResourceRetrievePending{ResourceId: resourceID})
	require.Error(t, err)
	_, err = coapconv.NewCoapResourceDeleteRequest(t.Context(), messagePool, &events.ResourceDeletePending{ResourceId: resourceID})
	require.Error(t, err)
	_, err = coapconv.NewCoapResourceUpdateRequest(t.Context(), messagePool, &events.ResourceUpdatePending{ResourceId: resourceID, Content: content})
	require.Error(t, err)
	_, err = coapconv.NewCoapResourceCreateRequest(t.Context(), messagePool, &events.ResourceCreatePending{ResourceId: resourceID, Content: content})
	require.Error(t, err)
}
