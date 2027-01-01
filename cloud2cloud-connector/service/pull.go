package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/plgd-dev/device/v2/schema"
	"github.com/plgd-dev/device/v2/schema/device"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	pbIS "github.com/plgd-dev/hub/v2/identity-store/pb"
	"github.com/plgd-dev/hub/v2/internal/math"
	"github.com/plgd-dev/hub/v2/pkg/log"
	kitNetGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	pkgHttpUri "github.com/plgd-dev/hub/v2/pkg/net/http/uri"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	raService "github.com/plgd-dev/hub/v2/resource-aggregate/service"
	"github.com/plgd-dev/kit/v2/codec/json"
	"go.opentelemetry.io/otel/trace"
)

type Device struct {
	Device device.Device `json:"device"`
	Status string        `json:"status"`
}

type RetrieveDeviceWithLinksResponse struct {
	Device
	Links []schema.ResourceLink `json:"links"`
}

type pullDevicesHandler struct {
	s                   *Store
	isClient            pbIS.IdentityStoreClient
	raClient            raService.ResourceAggregateClient
	devicesSubscription *DevicesSubscription
	subscriptionManager *SubscriptionManager
	provider            *oauth2.PlgdProvider
	triggerTask         OnTaskTrigger
	tracerProvider      trace.TracerProvider
}

func getOwnerDevices(ctx context.Context, isClient pbIS.IdentityStoreClient) (map[string]bool, error) {
	getDevicesClient, err := isClient.GetDevices(ctx, &pbIS.GetDevicesRequest{})
	if err != nil {
		return nil, fmt.Errorf("cannot get owned devices: %w", err)
	}
	defer func() {
		if err := getDevicesClient.CloseSend(); err != nil {
			log.Errorf("failed to close user devices client: %w", err)
		}
	}()
	ownerDevices := make(map[string]bool)
	for {
		device, err := getDevicesClient.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("cannot get owned devices: %w", err)
		}
		if device == nil {
			continue
		}

		ownerDevices[device.GetDeviceId()] = true
	}
	return ownerDevices, nil
}

func Get(ctx context.Context, tracerProvider trace.TracerProvider, url string, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud, v interface{}) error {
	client := linkedCloud.GetHTTPClient(tracerProvider)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}

	req.Header.Set(AuthorizationHeader, AuthorizationBearerPrefix+string(linkedAccount.Data.Target().AccessToken))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Connection", "close")
	req.Close = true

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if errC := resp.Body.Close(); errC != nil {
			log.Errorf("failed to close response body: %w", errC)
		}
	}()
	buf, err := readLinkedCloudResponse(resp.Body)
	if err != nil {
		return err
	}
	err = json.Decode(buf, v)
	if err != nil {
		return fmt.Errorf("cannot decode body: %w", err)
	}
	return nil
}

// maxLinkedCloudResponseBodySize limits the size of a response from a linked cloud.
const maxLinkedCloudResponseBodySize = 64 * 1024 * 1024

// readLinkedCloudResponse reads the whole body of a response from a linked cloud, but at most maxLinkedCloudResponseBodySize bytes.
func readLinkedCloudResponse(r io.Reader) ([]byte, error) {
	buf, err := io.ReadAll(io.LimitReader(r, maxLinkedCloudResponseBodySize+1))
	if err != nil {
		return nil, err
	}
	if len(buf) > maxLinkedCloudResponseBodySize {
		return nil, fmt.Errorf("body exceeds the limit of %v bytes", maxLinkedCloudResponseBodySize)
	}
	return buf, nil
}

func publishDeviceResources(ctx context.Context, raClient raService.ResourceAggregateClient, deviceID string, linkedAccount store.LinkedAccount,
	linkedCloud store.LinkedCloud, dev RetrieveDeviceWithLinksResponse, triggerTask OnTaskTrigger,
) error {
	var errs []error
	ctx = kitNetGrpc.CtxWithToken(ctx, linkedAccount.Data.Origin().AccessToken.String())
	for _, link := range dev.Links {
		link.DeviceID = deviceID
		href, err := removeDeviceIDFromHref(link.Href)
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot publish resource of device %v: %w", deviceID, err))
			continue
		}
		link.Href = href
		err = publishResource(ctx, raClient, link, &commands.CommandMetadata{
			ConnectionId: linkedAccount.ID,
			Sequence:     math.CastTo[uint64](time.Now().UnixNano()),
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot publish resource %v%v: %w", deviceID, link.Href, err))
			continue
		}
		if linkedCloud.SupportedSubscriptionEvents.NeedPullResources() {
			continue
		}
		triggerTask(Task{
			taskType:      TaskType_SubscribeToResource,
			linkedAccount: linkedAccount,
			linkedCloud:   linkedCloud,
			deviceID:      deviceID,
			href:          href,
		})
	}
	return errors.Join(errs...)
}

func toConnectionStatus(status string) commands.Connection_Status {
	if strings.ToLower(status) == "online" {
		return commands.Connection_ONLINE
	}
	return commands.Connection_OFFLINE
}

func toConnectionProtocol(status string) commands.Connection_Protocol {
	if strings.ToLower(status) == "online" {
		return commands.Connection_C2C
	}
	return commands.Connection_UNKNOWN
}

func (p *pullDevicesHandler) triggerTaskForDevice(ctx context.Context, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud, dev RetrieveDeviceWithLinksResponse) error {
	deviceID := dev.Device.Device.ID
	if linkedCloud.SupportedSubscriptionEvents.StaticDeviceEvents {
		p.triggerTask(Task{
			taskType:      TaskType_PullDevice,
			linkedAccount: linkedAccount,
			linkedCloud:   linkedCloud,
			deviceID:      deviceID,
		})
		return nil
	}

	if linkedCloud.SupportedSubscriptionEvents.NeedPullDevice() {
		return publishDeviceResources(ctx, p.raClient, deviceID, linkedAccount, linkedCloud, dev, p.triggerTask)
	}

	if _, ok := p.s.LoadDeviceSubscription(linkedCloud.ID, linkedAccount.ID, deviceID); ok {
		return nil
	}
	p.triggerTask(Task{
		taskType:      TaskType_SubscribeToDevice,
		linkedAccount: linkedAccount,
		linkedCloud:   linkedCloud,
		deviceID:      deviceID,
	})
	return nil
}

func (p *pullDevicesHandler) deleteDevice(ctx context.Context, userID, deviceID string) error {
	var errs []error
	err := p.devicesSubscription.Delete(userID, deviceID)
	if err != nil {
		errs = append(errs, fmt.Errorf("cannot delete device %v from devicesSubscription: %w", deviceID, err))
	}
	resp, err := p.isClient.DeleteDevices(ctx, &pbIS.DeleteDevicesRequest{
		DeviceIds: []string{deviceID},
	})
	if err != nil {
		errs = append(errs, fmt.Errorf("cannot delete device %v: %w", deviceID, err))
	}
	if err == nil && len(resp.GetDeviceIds()) != 1 {
		errs = append(errs, fmt.Errorf("cannot remove device %v", deviceID))
	}
	return errors.Join(errs...)
}

func (p *pullDevicesHandler) pullDevices(ctx context.Context, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud, devices []RetrieveDeviceWithLinksResponse) (bool, error) {
	var errs []error
	registeredDevices, err := getOwnerDevices(ctx, p.isClient)
	if err != nil {
		return false, err
	}

	for _, dev := range devices {
		deviceID := dev.Device.Device.ID
		if err = validateDeviceID(deviceID); err != nil {
			errs = append(errs, err)
			continue
		}
		ok := registeredDevices[deviceID]
		if !ok {
			_, err = p.isClient.AddDevice(ctx, &pbIS.AddDeviceRequest{
				DeviceId: deviceID,
			})
			if err != nil {
				errs = append(errs, fmt.Errorf("cannot addDevice %v: %w", deviceID, err))
				continue
			}
		}
		delete(registeredDevices, deviceID)
		// subscribe to pending commands only for devices owned by the user of the linked account
		err = p.devicesSubscription.Add(ctx, deviceID, linkedAccount, linkedCloud)
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot add device %v to devicesSubscription: %w", deviceID, err))
		}
		_, err = p.raClient.UpdateDeviceMetadata(ctx, &commands.UpdateDeviceMetadataRequest{
			DeviceId: deviceID,
			Update: &commands.UpdateDeviceMetadataRequest_Connection{
				Connection: &commands.Connection{
					Status:   toConnectionStatus(dev.Status),
					Protocol: toConnectionProtocol(dev.Status),
				},
			},
			CommandMetadata: &commands.CommandMetadata{
				ConnectionId: linkedAccount.ID,
				Sequence:     math.CastTo[uint64](time.Now().UnixNano()),
			},
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot update cloud status: %v: %w", deviceID, err))
		}
	}

	userID := linkedAccount.UserID
	for deviceID := range registeredDevices {
		if err := p.deleteDevice(ctx, userID, deviceID); err != nil {
			errs = append(errs, err)
		}
	}
	return true, errors.Join(errs...)
}

func (p *pullDevicesHandler) getDevicesWithResourceLinks(ctx context.Context, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) error {
	var devices []RetrieveDeviceWithLinksResponse
	err := Get(ctx, p.tracerProvider, linkedCloud.Endpoint.URL+"/devices", linkedAccount, linkedCloud, &devices)
	if err != nil {
		return err
	}

	var errs []error
	ctx = kitNetGrpc.CtxWithToken(ctx, linkedAccount.Data.Origin().AccessToken.String())
	if linkedCloud.SupportedSubscriptionEvents.NeedPullDevices() {
		ok, pullErrors := p.pullDevices(ctx, linkedAccount, linkedCloud, devices)
		if !ok {
			return pullErrors
		}
		errs = append(errs, pullErrors)
	}

	for _, dev := range devices {
		if err := p.triggerTaskForDevice(ctx, linkedAccount, linkedCloud, dev); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type Representation struct {
	Href           string      `json:"href"`
	Representation interface{} `json:"rep"`
}

type RetrieveDeviceContentAllResponse struct {
	Device
	Links []Representation `json:"links"`
}

// removeDeviceIDFromHref converts /{deviceID}/{href} to /{href}.
func removeDeviceIDFromHref(href string) (string, error) {
	hrefsp := strings.Split(href, "/")
	if len(hrefsp) < 3 {
		return "", fmt.Errorf("invalid href %q: expected /{deviceID}/{href}", href)
	}
	return "/" + strings.Join(hrefsp[2:], "/"), nil
}

func (p *pullDevicesHandler) notifyResourceChanged(ctx context.Context, linkedAccount store.LinkedAccount, deviceID string, link Representation) error {
	href, err := removeDeviceIDFromHref(link.Href)
	if err != nil {
		return fmt.Errorf("cannot notifyResourceChanged of device %v: %w", deviceID, err)
	}
	link.Href = href
	body, err := json.Encode(link.Representation)
	if err != nil {
		return err
	}

	_, err = p.raClient.NotifyResourceChanged(ctx, &commands.NotifyResourceChangedRequest{
		ResourceId: commands.NewResourceID(deviceID, pkgHttpUri.CanonicalHref(link.Href)),
		CommandMetadata: &commands.CommandMetadata{
			ConnectionId: linkedAccount.ID,
			Sequence:     math.CastTo[uint64](time.Now().UnixNano()),
		},
		Content: &commands.Content{
			Data:              body,
			ContentType:       message.AppJSON.String(),
			CoapContentFormat: int32(message.AppJSON),
		},
	})
	log.Debugf("notifyResourceChanged %v%v: %v", deviceID, link.Href, string(body))
	if err != nil {
		return fmt.Errorf("cannot notifyResourceChanged %v%v: %w", deviceID, link.Href, err)
	}
	return nil
}

func (p *pullDevicesHandler) getDevicesWithResourceValues(ctx context.Context, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) error {
	var devices []RetrieveDeviceContentAllResponse
	err := Get(ctx, p.tracerProvider, linkedCloud.Endpoint.URL+"/devices?content=all", linkedAccount, linkedCloud, &devices)
	if err != nil {
		return err
	}

	var errs []error
	ctx = kitNetGrpc.CtxWithToken(ctx, linkedAccount.Data.Origin().AccessToken.String())
	for _, dev := range devices {
		deviceID := dev.Device.Device.ID
		for _, link := range dev.Links {
			if err := p.notifyResourceChanged(ctx, linkedAccount, deviceID, link); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

const refreshTokensTimeout = 30 * time.Second

type tokenRefresher interface {
	Refresh(ctx context.Context, refreshToken string) (*oauth2.Token, error)
}

// refreshTokens returns the linked account with valid tokens. The tokens are taken from the store because the given
// linked account can be outdated: a refresh token can be used only once, and storing an outdated token would discard
// the refreshed one.
func refreshTokens(ctx context.Context, traceProvider trace.TracerProvider, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud, provider tokenRefresher, s *Store) (store.LinkedAccount, error) {
	r := tokensRefresher{provider: provider, store: s, tracerProvider: traceProvider}
	return r.refresh(ctx, linkedAccount, linkedCloud, refreshOptions{})
}

type tokensRefresher struct {
	provider       tokenRefresher
	store          *Store
	tracerProvider trace.TracerProvider
}

type refreshOptions struct {
	// backoff is the minimal time between a failed attempt to refresh or store the tokens and the next one
	backoff time.Duration
	// originOnly skips refreshing of the target token
	originOnly bool
}

func (r tokensRefresher) refresh(ctx context.Context, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud, opts refreshOptions) (store.LinkedAccount, error) {
	data, unlock, err := r.store.lockLinkedAccountTokens(ctx, linkedAccount.LinkedCloudID, linkedAccount.ID)
	if err != nil {
		return store.LinkedAccount{}, fmt.Errorf("cannot refresh tokens: %w", err)
	}
	defer unlock()
	if time.Since(data.refreshFailedAt) < opts.backoff {
		return store.LinkedAccount{}, errors.New("cannot refresh tokens: the last refresh failed recently")
	}
	linkedAccount, err = r.refreshLocked(ctx, data, linkedAccount, linkedCloud, opts)
	data.refreshFailedAt = time.Time{}
	if err != nil {
		data.refreshFailedAt = time.Now()
	}
	return linkedAccount, err
}

// refreshLocked refreshes the tokens of the linked account locked by lockLinkedAccountTokens.
func (r tokensRefresher) refreshLocked(ctx context.Context, data *LinkedAccountData, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud, opts refreshOptions) (store.LinkedAccount, error) {
	// a refresh token can be used only once, so a started refresh is finished also when the caller is canceled
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTokensTimeout)
	defer cancel()
	linkedAccount, ok := r.store.LoadLinkedAccount(linkedAccount.LinkedCloudID, linkedAccount.ID)
	if !ok {
		return store.LinkedAccount{}, errors.New("cannot refresh tokens: linked account not found")
	}
	if data.needStoreTokens(opts.backoff) {
		if err := r.store.storeRefreshedTokens(ctx, data, linkedAccount); err != nil {
			return store.LinkedAccount{}, fmt.Errorf("cannot store refreshed tokens: %w", err)
		}
	}

	if !linkedAccount.Data.Origin().IsValidAccessToken() {
		originToken, errR := r.provider.Refresh(ctx, linkedAccount.Data.Origin().RefreshToken)
		if errR != nil {
			return store.LinkedAccount{}, fmt.Errorf("cannot refresh origin cloud token: %w", errR)
		}
		linkedAccount.Data = linkedAccount.Data.SetOrigin(*originToken)
		// stored before the target token is refreshed, which can fail
		if err := r.store.storeRefreshedTokens(ctx, data, linkedAccount); err != nil {
			return store.LinkedAccount{}, fmt.Errorf("cannot store refreshed origin cloud token: %w", err)
		}
	}

	if opts.originOnly {
		return linkedAccount, nil
	}
	ctx = linkedCloud.CtxWithHTTPClient(ctx, r.tracerProvider)
	targetToken, targetRefreshed, err := linkedAccount.Data.Target().Refresh(ctx, linkedCloud.OAuth.ToDefaultOAuth2())
	if err != nil {
		return store.LinkedAccount{}, fmt.Errorf("cannot refresh target cloud token: %w", err)
	}
	if targetRefreshed {
		linkedAccount.Data = linkedAccount.Data.SetTarget(targetToken)
		if err = r.store.storeRefreshedTokens(ctx, data, linkedAccount); err != nil {
			return store.LinkedAccount{}, fmt.Errorf("cannot store refreshed target cloud token: %w", err)
		}
	}
	return linkedAccount, nil
}

func (p *pullDevicesHandler) pullDevicesFromAccount(ctx context.Context, linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) error {
	linkedAccount, err := refreshTokens(ctx, p.tracerProvider, linkedAccount, linkedCloud, p.provider, p.s)
	if err != nil {
		return err
	}
	var errs []error
	if linkedCloud.SupportedSubscriptionEvents.NeedPullDevices() || linkedCloud.SupportedSubscriptionEvents.NeedPullDevice() {
		err = p.getDevicesWithResourceLinks(ctx, linkedAccount, linkedCloud)
		if err != nil {
			errs = append(errs, err)
		}
	}
	if linkedCloud.SupportedSubscriptionEvents.NeedPullResources() {
		err = p.getDevicesWithResourceValues(ctx, linkedAccount, linkedCloud)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *pullDevicesHandler) pullLinkedAccountsDevices(ctx context.Context) {
	data := p.s.DumpLinkedAccounts()
	var wg sync.WaitGroup
	for _, d := range data {
		log.Debugf("pulling devices for linked account %v of linked cloud %v", d.linkedAccount.ID, d.linkedCloud.ID)
		wg.Add(1)
		go func(linkedAccount store.LinkedAccount, linkedCloud store.LinkedCloud) {
			defer wg.Done()
			defer recoverPanic("pull devices for linked account " + linkedAccount.ID)
			err := p.pullDevicesFromAccount(ctx, linkedAccount, linkedCloud)
			if err != nil {
				log.Errorf("cannot pull devices for linked account %v of linked cloud %v: %w", linkedAccount.ID, linkedCloud.ID, err)
			}
		}(d.linkedAccount, d.linkedCloud)
	}

	wg.Wait()
}

func (p *pullDevicesHandler) runDevicePulling(ctx context.Context, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	p.pullLinkedAccountsDevices(ctx)
	<-ctx.Done()
	return !errors.Is(ctx.Err(), context.Canceled)
}
