package service

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gorilla/mux"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	pkgGrpc "github.com/plgd-dev/hub/v2/pkg/net/grpc"
	pkgHttp "github.com/plgd-dev/hub/v2/pkg/net/http"
)

var errSubscriptionNotFound = errors.New("not found")

func ownerFromToken(ownerClaim, token string) (string, error) {
	return pkgGrpc.ParseOwnerFromJwtToken(ownerClaim, token)
}

// checkSubscriptionAccess verifies that the subscription belongs to the owner of the request and that it is
// addressed by the right path. A subscription of another owner is reported as not found.
func checkSubscriptionAccess(ownerClaim string, r *http.Request, sub store.Subscription, typ store.Type) (int, error) {
	token, err := pkgHttp.GetToken(r.Header.Get("Authorization"))
	if err != nil {
		return http.StatusUnauthorized, fmt.Errorf("invalid accessToken(%w)", err)
	}
	owner, err := ownerFromToken(ownerClaim, token)
	if err != nil {
		return http.StatusUnauthorized, fmt.Errorf("invalid accessToken(%w)", err)
	}
	subOwner, err := ownerFromToken(ownerClaim, sub.AccessToken)
	if err != nil || subOwner != owner {
		return http.StatusNotFound, errSubscriptionNotFound
	}
	if sub.Type != typ {
		return http.StatusNotFound, errSubscriptionNotFound
	}
	routeVars := mux.Vars(r)
	if deviceID := routeVars[deviceIDKey]; sub.DeviceID != deviceID {
		return http.StatusBadRequest, fmt.Errorf("invalid device(%v) for subscription", deviceID)
	}
	if href := routeVars[hrefKey]; sub.Href != href {
		return http.StatusBadRequest, fmt.Errorf("invalid resource(%v) for subscription", href)
	}
	return http.StatusOK, nil
}

// loadSubscription returns the subscription addressed by the request if the caller is allowed to access it.
func (rh *RequestHandler) loadSubscription(r *http.Request, typ store.Type) (store.Subscription, int, error) {
	subscriptionID := mux.Vars(r)[subscriptionIDKey]
	sub, ok := rh.subMgr.Load(subscriptionID)
	if !ok {
		return store.Subscription{}, http.StatusNotFound, errSubscriptionNotFound
	}
	if code, err := checkSubscriptionAccess(rh.ownerClaim, r, sub, typ); err != nil {
		return store.Subscription{}, code, err
	}
	return sub, http.StatusOK, nil
}
