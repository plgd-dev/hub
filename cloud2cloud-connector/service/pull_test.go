package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/plgd-dev/device/v2/schema"
	"github.com/plgd-dev/device/v2/schema/device"
	pbIS "github.com/plgd-dev/hub/v2/identity-store/pb"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	raService "github.com/plgd-dev/hub/v2/resource-aggregate/service"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRemoveDeviceIDFromHref(t *testing.T) {
	tests := []struct {
		name    string
		href    string
		want    string
		wantErr bool
	}{
		{name: "valid", href: "/deviceID/light/1", want: "/light/1"},
		{name: "device only", href: "/deviceID/", want: "/"},
		{name: "empty", href: "", wantErr: true},
		{name: "no slash", href: "x", wantErr: true},
		{name: "no device", href: "/x", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := removeDeviceIDFromHref(tt.href)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestReadLinkedCloudResponse(t *testing.T) {
	buf, err := readLinkedCloudResponse(bytes.NewReader(make([]byte, 16)))
	require.NoError(t, err)
	require.Len(t, buf, 16)
	_, err = readLinkedCloudResponse(bytes.NewReader(make([]byte, maxLinkedCloudResponseBodySize+1)))
	require.Error(t, err)
}

type testRAClient struct {
	raService.ResourceAggregateClient
	published []*commands.PublishResourceLinksRequest
}

func (c *testRAClient) PublishResourceLinks(_ context.Context, in *commands.PublishResourceLinksRequest, _ ...grpc.CallOption) (*commands.PublishResourceLinksResponse, error) {
	c.published = append(c.published, in)
	return &commands.PublishResourceLinksResponse{}, nil
}

func TestPublishDeviceResourcesMalformedLinks(t *testing.T) {
	const deviceID = "deviceID"
	linkedCloud := newTestLinkedCloud("cloud", "")
	// resources are not subscribed, so no task is triggered
	linkedCloud.SupportedSubscriptionEvents.Resource = nil
	linkedAccount := newTestLinkedAccount("account", "user")
	raClient := &testRAClient{}
	err := publishDeviceResources(context.Background(), raClient, deviceID, linkedAccount, linkedCloud, RetrieveDeviceWithLinksResponse{
		Links: []schema.ResourceLink{
			{Href: "x"},
			{Href: ""},
			{Href: "/" + deviceID + "/light"},
			{Href: "/" + deviceID + "/switch", Policy: &schema.Policy{BitMask: schema.Discoverable | schema.Observable}},
		},
	}, func(Task) {})
	require.Error(t, err)
	require.Len(t, raClient.published, 2)
	require.Equal(t, "/light", raClient.published[0].GetResources()[0].GetHref())
	require.Equal(t, int32(0), raClient.published[0].GetResources()[0].GetPolicy().GetBitFlags())
	require.Equal(t, "/switch", raClient.published[1].GetResources()[0].GetHref())
	require.Equal(t, int32(schema.Discoverable|schema.Observable), raClient.published[1].GetResources()[0].GetPolicy().GetBitFlags())
}

func TestRecoverPanic(t *testing.T) {
	require.NotPanics(t, func() {
		defer recoverPanic("test")
		panic("test")
	})
}

func TestTaskString(t *testing.T) {
	task := Task{
		taskType:      TaskType_PullDevice,
		linkedCloud:   newTestLinkedCloud("cloud", ""),
		linkedAccount: newTestLinkedAccount("account", "user"),
		deviceID:      "deviceID",
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		requireNoSecrets(t, fmt.Sprintf(format, task))
	}
	requireNoSecrets(t, fmt.Sprintf("%+v", Subscription{ID: "sub", SigningSecret: testSigningSecret}))
	requireNoSecrets(t, fmt.Sprintf("%#v", Subscription{ID: "sub", SigningSecret: testSigningSecret}))
}

type testDevicesStream struct {
	grpc.ServerStreamingClient[pbIS.Device]
}

func (testDevicesStream) Recv() (*pbIS.Device, error) { return nil, io.EOF }
func (testDevicesStream) CloseSend() error            { return nil }

// testISClient refuses every device, like identity-store does for a device owned by another user.
type testISClient struct {
	pbIS.IdentityStoreClient
	added []string
}

func (c *testISClient) GetDevices(context.Context, *pbIS.GetDevicesRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pbIS.Device], error) {
	return testDevicesStream{}, nil
}

func (c *testISClient) AddDevice(_ context.Context, in *pbIS.AddDeviceRequest, _ ...grpc.CallOption) (*pbIS.AddDeviceResponse, error) {
	c.added = append(c.added, in.GetDeviceId())
	return nil, status.Error(codes.PermissionDenied, "device is owned by another user")
}

func TestPullDevicesDoesNotSubscribeToForeignDevices(t *testing.T) {
	isClient := &testISClient{}
	p := &pullDevicesHandler{
		isClient: isClient,
		// the subscriber is nil, so the test panics if a subscription is created
		devicesSubscription: NewDevicesSubscription(context.Background(), tokensRefresher{}, nil, nil, nil, 0),
	}
	devices := []RetrieveDeviceWithLinksResponse{
		{Device: Device{Device: device.Device{ID: "*"}, Status: "online"}},
		{Device: Device{Device: device.Device{ID: "11111111-1111-4111-8111-111111111111"}, Status: "online"}},
	}
	_, err := p.pullDevices(context.Background(), newTestLinkedAccount("account", "attacker"), newTestLinkedCloud("cloud", ""), devices)
	require.Error(t, err)
	require.Equal(t, []string{"11111111-1111-4111-8111-111111111111"}, isClient.added)
}
