package service

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gorilla/mux"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	pkgHttp "github.com/plgd-dev/hub/v2/pkg/net/http"
	pkgJwt "github.com/plgd-dev/hub/v2/pkg/security/jwt"
)

var errSubscriptionNotFound = errors.New("not found")

// ownerFromRequest returns the access token of the request and the owner from its verified claims.
func (rh *RequestHandler) ownerFromRequest(r *http.Request) (string, string, error) {
	token, err := pkgHttp.GetToken(r.Header.Get("Authorization"))
	if err != nil {
		return "", "", fmt.Errorf("invalid accessToken(%w)", err)
	}
	if rh.validator == nil {
		return "", "", errors.New("invalid accessToken(validator is not set)")
	}
	claims := pkgJwt.Claims{}
	if err = rh.validator.ParseWithClaims(r.Context(), token, &claims); err != nil {
		return "", "", fmt.Errorf("invalid accessToken(%w)", err)
	}
	owner, err := claims.GetOwner(rh.ownerClaim)
	if err != nil {
		return "", "", fmt.Errorf("invalid accessToken(%w)", err)
	}
	if owner == "" {
		return "", "", fmt.Errorf("invalid accessToken(claim '%v' was not found)", rh.ownerClaim)
	}
	return token, owner, nil
}

// checkSubscriptionAccess verifies that the subscription belongs to the owner of the request and that it is
// addressed by the right path. A subscription of another owner is reported as not found.
func (rh *RequestHandler) checkSubscriptionAccess(r *http.Request, sub store.Subscription, typ store.Type) (int, error) {
	_, owner, err := rh.ownerFromRequest(r)
	if err != nil {
		return http.StatusUnauthorized, err
	}
	if sub.Owner == "" || sub.Owner != owner {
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
	if code, err := rh.checkSubscriptionAccess(r, sub, typ); err != nil {
		return store.Subscription{}, code, err
	}
	return sub, http.StatusOK, nil
}
