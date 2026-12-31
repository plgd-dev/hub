package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	pkgGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
)

// setOriginToken sets the token of the origin cloud. The devices of the linked account are registered for the owner
// of the token, which must be the user who started the linking.
func (rh *RequestHandler) setOriginToken(data ProvisionCacheData, token oauth2.Token) (ProvisionCacheData, error) {
	owner, err := pkgGrpc.ParseOwnerFromJwtToken(rh.ownerClaim, token.AccessToken.String())
	if err != nil {
		return data, fmt.Errorf("cannot get owner of origin cloud access token: %w", err)
	}
	if owner != data.linkedAccount.UserID {
		return data, errors.New("origin cloud access token belongs to another user")
	}
	data.linkedAccount.Data = data.linkedAccount.Data.SetOrigin(token)
	return data, nil
}

func (rh *RequestHandler) handleLinkedData(ctx context.Context, data ProvisionCacheData, authCode string) (ProvisionCacheData, error) {
	if !data.linkedAccount.Data.HasOrigin() {
		token, err := rh.provider.Exchange(ctx, authCode)
		if err != nil {
			return data, fmt.Errorf("cannot exchange origin cloud authorization code for access token: %w", err)
		}
		return rh.setOriginToken(data, *token)
	}

	if !data.linkedAccount.Data.HasTarget() {
		oauth := rh.targetOAuthConfig(data.linkedCloud).ToDefaultOAuth2()
		ctx = data.linkedCloud.CtxWithHTTPClient(ctx, rh.tracerProvider)
		token, err := oauth.Exchange(ctx, authCode)
		if err != nil {
			return data, fmt.Errorf("cannot exchange target cloud authorization code for access token: %w", err)
		}
		data.linkedAccount.Data = data.linkedAccount.Data.SetTarget(oauth2.Token{
			AccessToken:  oauth2.AccessToken(token.AccessToken),
			Expiry:       token.Expiry,
			RefreshToken: token.RefreshToken,
		})
		return data, nil
	}

	return data, nil
}

// startLinking redirects the browser to the login to the origin cloud.
func (rh *RequestHandler) startLinking(w http.ResponseWriter, r *http.Request, key string) (int, error) {
	data, ok := rh.pullOutProvisionData(key)
	if !ok || data.browserBinding != "" {
		return http.StatusBadRequest, errors.New("invalid/expired linking")
	}
	return rh.handleOAuth(w, r, data.linkedAccount, data.linkedCloud)
}

func (rh *RequestHandler) oAuthCallback(w http.ResponseWriter, r *http.Request) (int, error) {
	if key := r.URL.Query().Get(linkingKey); key != "" && r.Method == http.MethodGet {
		return rh.startLinking(w, r, key)
	}
	authCode := r.FormValue("code")
	state := r.FormValue("state")

	data, ok := rh.pullOutProvisionData(state)
	if !ok {
		return http.StatusBadRequest, errors.New("invalid/expired OAuth state")
	}
	if err := checkBrowserBinding(r, state, data); err != nil {
		return http.StatusForbidden, err
	}
	// the cookie is not needed anymore
	http.SetCookie(w, newBrowserBindingCookie(state, "", -1, data.responseMode))
	newData, err := rh.handleLinkedData(r.Context(), data, authCode)
	if err != nil {
		return http.StatusBadRequest, err
	}

	if !newData.linkedAccount.Data.HasOrigin() {
		return http.StatusInternalServerError, fmt.Errorf("invalid linked data state(%v)", newData.linkedAccount.Data.State)
	}

	if !newData.linkedAccount.Data.HasTarget() {
		return rh.handleOAuth(w, r, newData.linkedAccount, newData.linkedCloud)
	}

	id, err := uuid.NewRandom()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	newData.linkedAccount.ID = id.String()
	_, _, err = rh.store.LoadOrCreateLinkedAccount(r.Context(), newData.linkedAccount)
	if err != nil {
		return http.StatusBadRequest, fmt.Errorf("cannot store linked account %v: %w", newData.linkedAccount.ID, err)
	}
	if newData.linkedCloud.SupportedSubscriptionEvents.NeedPullDevices() {
		return http.StatusOK, nil
	}
	rh.triggerTask(Task{
		taskType:      TaskType_SubscribeToDevices,
		linkedAccount: newData.linkedAccount,
		linkedCloud:   newData.linkedCloud,
	})

	return http.StatusOK, nil
}

func (rh *RequestHandler) OAuthCallback(w http.ResponseWriter, r *http.Request) {
	if statusCode, err := rh.oAuthCallback(w, r); err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot process oauth callback: %w", err), statusCode, w)
	}
}
