package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
)

// testOriginProvider refreshes the origin token.
type testOriginProvider struct {
	used      sync.Map
	onRefresh func()
}

func (p *testOriginProvider) Refresh(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	if p.onRefresh != nil {
		p.onRefresh()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, used := p.used.LoadOrStore(refreshToken, true); used {
		return nil, errors.New("refresh token was already used")
	}
	return &oauth2.Token{AccessToken: "new-origin", RefreshToken: "new-origin-refresh", Expiry: time.Now().Add(time.Hour)}, nil
}

// savingDB keeps the last stored linked account.
type savingDB struct {
	testDB
	saved    atomic.Pointer[store.LinkedAccount]
	attempts atomic.Int32
	err      error
}

func (d *savingDB) UpdateLinkedAccount(ctx context.Context, l store.LinkedAccount) error {
	d.attempts.Add(1)
	if err := errors.Join(ctx.Err(), d.err); err != nil {
		return err
	}
	d.saved.Store(&l)
	return nil
}

func expire(token oauth2.Token) oauth2.Token {
	token.Expiry = time.Now().Add(-time.Hour)
	return token
}

// newTestTokenServer creates a token endpoint of the target cloud.
func newTestTokenServer(fails bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fails {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-target","refresh_token":"new-target-refresh","token_type":"bearer","expires_in":3600}`))
	}))
}

// refreshTokensConcurrently refreshes the tokens by more callers which hold the same outdated account. A refresh token
// can be used only once.
func refreshTokensConcurrently(account store.LinkedAccount, cloud store.LinkedCloud, provider tokenRefresher, s *Store) []error {
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = refreshTokens(context.Background(), noop.NewTracerProvider(), account, cloud, provider, s)
		}()
	}
	wg.Wait()
	return errs
}

func TestRefreshTokens(t *testing.T) {
	tests := []struct {
		name          string
		originExpired bool
		targetExpired bool
		targetFails   bool
		wantErr       bool
		wantOrigin    string // stored, empty if nothing is stored
		wantTarget    string
	}{
		{name: "valid tokens"},
		{name: "origin", originExpired: true, wantOrigin: "new-origin", wantTarget: testTargetAccessToken},
		{name: "target", targetExpired: true, wantOrigin: testOriginAccessToken, wantTarget: "new-target"},
		{name: "both", originExpired: true, targetExpired: true, wantOrigin: "new-origin", wantTarget: "new-target"},
		{name: "both, target fails", originExpired: true, targetExpired: true, targetFails: true, wantErr: true, wantOrigin: "new-origin", wantTarget: testTargetAccessToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := newTestTokenServer(tt.targetFails)
			defer target.Close()

			cloud := newTestLinkedCloud("cloud", "creator")
			cloud.OAuth.TokenURL = target.URL
			account := newTestLinkedAccount("account", "user")
			if tt.originExpired {
				account.Data = account.Data.SetOrigin(expire(account.Data.Origin()))
			}
			if tt.targetExpired {
				account.Data = account.Data.SetTarget(expire(account.Data.Target()))
			}
			db := &savingDB{}
			s := &Store{cache: NewCache(), db: db}
			s.cache.LoadOrCreateCloud(cloud)
			_, _, err := s.cache.LoadOrCreateLinkedAccount(account)
			require.NoError(t, err)
			provider := &testOriginProvider{}

			for _, err := range refreshTokensConcurrently(account, cloud, provider, s) {
				require.Equal(t, tt.wantErr, err != nil, err)
			}

			saved := db.saved.Load()
			if tt.wantOrigin == "" {
				require.Nil(t, saved)
				return
			}
			require.NotNil(t, saved)
			require.Equal(t, tt.wantOrigin, saved.Data.Origin().AccessToken.String())
			require.Equal(t, tt.wantTarget, saved.Data.Target().AccessToken.String())
			cached, ok := s.LoadLinkedAccount("cloud", "account")
			require.True(t, ok)
			require.Equal(t, saved.Data, cached.Data)
		})
	}
}

func TestRefreshTokensOfDeletedLinkedAccount(t *testing.T) {
	db := &savingDB{}
	s := &Store{cache: NewCache(), db: db}
	cloud := newTestLinkedCloud("cloud", "creator")
	s.cache.LoadOrCreateCloud(cloud)
	_, err := refreshTokens(context.Background(), noop.NewTracerProvider(), newTestLinkedAccount("account", "user"), cloud, nil, s)
	require.Error(t, err)
	require.Nil(t, db.saved.Load())
}

func TestRefreshTokensAreNotLost(t *testing.T) {
	cloud := newTestLinkedCloud("cloud", "creator")
	account := newTestLinkedAccount("account", "user")
	account.Data = account.Data.SetOrigin(expire(account.Data.Origin()))
	db := &savingDB{err: errors.New("test")}
	s := &Store{cache: NewCache(), db: db}
	s.cache.LoadOrCreateCloud(cloud)
	_, _, err := s.cache.LoadOrCreateLinkedAccount(account)
	require.NoError(t, err)
	provider := &testOriginProvider{}
	refresh := func() {
		refreshed, errR := refreshTokens(context.Background(), noop.NewTracerProvider(), account, cloud, provider, s)
		require.NoError(t, errR)
		require.Equal(t, "new-origin", refreshed.Data.Origin().AccessToken.String())
	}

	// the database fails, the tokens are used from the cache
	refresh()
	refresh()
	require.Nil(t, db.saved.Load())

	// the tokens are stored when the database is available again, but only once
	db.err = nil
	refresh()
	saved := db.saved.Swap(nil)
	require.NotNil(t, saved)
	require.Equal(t, "new-origin", saved.Data.Origin().AccessToken.String())
	refresh()
	require.Nil(t, db.saved.Load())
}

func TestRefreshTokensCallerCanceled(t *testing.T) {
	cloud := newTestLinkedCloud("cloud", "creator")
	account := newTestLinkedAccount("account", "user")
	account.Data = account.Data.SetOrigin(expire(account.Data.Origin()))
	db := &savingDB{}
	s := &Store{cache: NewCache(), db: db}
	s.cache.LoadOrCreateCloud(cloud)
	_, _, err := s.cache.LoadOrCreateLinkedAccount(account)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = refreshTokens(ctx, noop.NewTracerProvider(), account, cloud, &testOriginProvider{onRefresh: cancel}, s)
	require.NoError(t, err)
	saved := db.saved.Load()
	require.NotNil(t, saved)
	require.Equal(t, "new-origin", saved.Data.Origin().AccessToken.String())
}
