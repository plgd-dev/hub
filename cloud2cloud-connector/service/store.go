package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/hub/v2/pkg/log"
)

const storeRefreshedTokensTimeout = 10 * time.Second

type Store struct {
	cache *Cache
	db    store.Store
	// refreshing is locked for reading while tokens are refreshed
	refreshing sync.RWMutex
	// closing refuses new refreshes (guarded by refreshing)
	closing bool
}

type cloudLoader struct {
	cache *Cache
}

func (h *cloudLoader) Handle(ctx context.Context, iter store.LinkedCloudIter) (err error) {
	for {
		var cloud store.LinkedCloud
		if !iter.Next(ctx, &cloud) {
			break
		}
		h.cache.LoadOrCreateCloud(cloud)
	}
	return iter.Err()
}

type linkedAccountLoader struct {
	cache *Cache
}

func (h *linkedAccountLoader) Handle(ctx context.Context, iter store.LinkedAccountIter) (err error) {
	for {
		var account store.LinkedAccount
		if !iter.Next(ctx, &account) {
			break
		}
		_, _, err := h.cache.LoadOrCreateLinkedAccount(account)
		if err != nil {
			log.Errorf("cannot load linked account %v of linked cloud %v: %w", account.ID, account.LinkedCloudID, err)
		}
	}
	return iter.Err()
}

func NewStore(ctx context.Context, db store.Store) (*Store, error) {
	cache := NewCache()
	hc := cloudLoader{
		cache: cache,
	}
	err := db.LoadLinkedClouds(ctx, store.Query{}, &hc)
	if err != nil {
		return nil, err
	}
	ha := linkedAccountLoader{
		cache: cache,
	}
	err = db.LoadLinkedAccounts(ctx, store.Query{}, &ha)
	if err != nil {
		return nil, err
	}
	return &Store{
		cache: cache,
		db:    db,
	}, nil
}

func (s *Store) LoadOrCreateCloud(ctx context.Context, cloud store.LinkedCloud) (store.LinkedCloud, bool, error) {
	err := s.db.InsertLinkedCloud(ctx, cloud)
	if err != nil {
		return store.LinkedCloud{}, false, err
	}
	cloud, loaded := s.cache.LoadOrCreateCloud(cloud)
	return cloud, loaded, nil
}

func (s *Store) LoadCloud(cloudID string) (store.LinkedCloud, bool) {
	return s.cache.LoadCloud(cloudID)
}

func (s *Store) LoadLinkedAccount(cloudID, linkedAccountID string) (store.LinkedAccount, bool) {
	_, linkedAccount, err := s.cache.loadLinkedAccount(cloudID, linkedAccountID)
	if err != nil {
		return store.LinkedAccount{}, false
	}
	return linkedAccount.LinkedAccount(), true
}

// needStoreTokens returns true when storing the refreshed tokens of the linked account failed and has to be repeated.
func (s *Store) needStoreTokens(cloudID, linkedAccountID string, backoff time.Duration) bool {
	_, data, err := s.cache.loadLinkedAccount(cloudID, linkedAccountID)
	return err == nil && data.needStoreTokens(backoff)
}

// lockLinkedAccountTokens waits until nobody else refreshes the tokens of the linked account and returns its cached
// data. The returned function must be called when the tokens are stored.
func (s *Store) lockLinkedAccountTokens(ctx context.Context, cloudID, linkedAccountID string) (*LinkedAccountData, func(), error) {
	_, data, err := s.cache.loadLinkedAccount(cloudID, linkedAccountID)
	if err != nil {
		return nil, nil, err
	}
	if err = data.refreshSem.Acquire(ctx, 1); err != nil {
		return nil, nil, err
	}
	s.refreshing.RLock()
	if s.closing {
		s.refreshing.RUnlock()
		data.refreshSem.Release(1)
		return nil, nil, errors.New("the service is being closed")
	}
	return data, func() {
		s.refreshing.RUnlock()
		data.refreshSem.Release(1)
	}, nil
}

// waitForRefreshes waits until the started refreshes are finished and refuses new ones. Without storing the new tokens
// before the database is closed, only the already used refresh tokens would be left.
func (s *Store) waitForRefreshes() {
	s.refreshing.Lock()
	defer s.refreshing.Unlock()
	s.closing = true
}

func (s *Store) LoadOrCreateLinkedAccount(ctx context.Context, linkedAccount store.LinkedAccount) (store.LinkedAccount, bool, error) {
	err := s.db.InsertLinkedAccount(ctx, linkedAccount)
	if err != nil {
		return store.LinkedAccount{}, false, err
	}
	return s.cache.LoadOrCreateLinkedAccount(linkedAccount)
}

func (s *Store) UpdateLinkedAccount(ctx context.Context, linkedAccount store.LinkedAccount) error {
	err := s.db.UpdateLinkedAccount(ctx, linkedAccount)
	if err != nil {
		return err
	}
	return s.cache.UpdateLinkedAccount(linkedAccount)
}

// storeRefreshedTokens stores the linked account with refreshed tokens. The previous refresh token cannot be used
// again, so the tokens are stored also when the caller is canceled. If the database fails, they are used from the cache
// and the next refreshTokens stores them. The tokens of the linked account must be locked.
func (s *Store) storeRefreshedTokens(ctx context.Context, data *LinkedAccountData, linkedAccount store.LinkedAccount) error {
	if err := s.cache.UpdateLinkedAccount(linkedAccount); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeRefreshedTokensTimeout)
	defer cancel()
	err := s.db.UpdateLinkedAccount(ctx, linkedAccount)
	if err == nil {
		data.storeFailedAt.Store(nil)
	} else {
		now := time.Now()
		data.storeFailedAt.Store(&now)
		log.Errorf("cannot store refreshed tokens of linked account %v to the database: %w", linkedAccount.ID, err)
	}
	return nil
}

func (s *Store) LoadOrCreateSubscription(sub Subscription) (SubscriptionData, bool, error) {
	return s.cache.LoadOrCreateSubscription(sub)
}

func (s *Store) LoadSubscription(subscripionID string) (SubscriptionData, bool) {
	return s.cache.LoadSubscription(subscripionID)
}

func (s *Store) LoadDevicesSubscription(cloudID, linkedAccountID string) (SubscriptionData, bool) {
	return s.cache.LoadDevicesSubscription(cloudID, linkedAccountID)
}

func (s *Store) LoadDeviceSubscription(cloudID, linkedAccountID, deviceID string) (SubscriptionData, bool) {
	return s.cache.LoadDeviceSubscription(cloudID, linkedAccountID, deviceID)
}

func (s *Store) LoadResourceSubscription(cloudID, linkedAccountID, deviceID, href string) (SubscriptionData, bool) {
	return s.cache.LoadResourceSubscription(cloudID, linkedAccountID, deviceID, href)
}

// Dump returns the linked clouds without secrets and the linked accounts accepted by the filter without tokens.
func (s *Store) Dump(filter func(store.LinkedAccount) bool) interface{} {
	return s.cache.Dump(filter)
}

func (s *Store) PullOutSubscription(subscripionID string) (SubscriptionData, bool) {
	return s.cache.PullOutSubscription(subscripionID)
}

func (s *Store) PullOutCloud(ctx context.Context, cloudID string) (*CloudData, error) {
	cloud, ok := s.cache.PullOutCloud(cloudID)
	if !ok {
		return cloud, errors.New("not found")
	}
	return cloud, s.db.RemoveLinkedCloud(ctx, cloudID)
}

func (s *Store) PullOutLinkedAccount(ctx context.Context, cloudID, linkedAccountID string) (*LinkedAccountData, error) {
	cloud, ok := s.cache.PullOutLinkedAccount(cloudID, linkedAccountID)
	if !ok {
		return cloud, errors.New("not found")
	}
	return cloud, s.db.RemoveLinkedAccount(ctx, linkedAccountID)
}

func (s *Store) PullOutDevice(cloudID, linkedAccountID, deviceID string) (*DeviceData, bool) {
	return s.cache.PullOutDevice(cloudID, linkedAccountID, deviceID)
}

func (s *Store) PullOutResource(cloudID, linkedAccountID, deviceID, href string) (*ResourceData, bool) {
	return s.cache.PullOutResource(cloudID, linkedAccountID, deviceID, href)
}

func (s *Store) DumpLinkedAccounts() []ProvisionCacheData {
	return s.cache.DumpLinkedAccounts()
}

func (s *Store) DumpDevices() []SubscriptionData {
	return s.cache.DumpDevices()
}

func (s *Store) DumpTasks() []Task {
	return s.cache.DumpTasks()
}
