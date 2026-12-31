package service

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/plgd-dev/hub/v2/pkg/log"
)

func (rh *RequestHandler) unsubscribe(w http.ResponseWriter, r *http.Request, typ store.Type) (int, error) {
	loaded, code, err := rh.loadSubscription(r, typ)
	if err != nil {
		return code, err
	}

	sub, err := rh.subMgr.PullOut(r.Context(), loaded.ID, loaded.Href)
	if errors.Is(err, errSubscriptionNotFound) {
		// removed meanwhile by another request
		return http.StatusNotFound, err
	}
	if err != nil {
		return http.StatusBadRequest, err
	}

	// The subscription is already removed, so a failed cancel event (e.g. an unreachable or refused events URL)
	// does not fail the request.
	if err = cancelSubscription(r.Context(), rh.emitEvent, sub); err != nil {
		log.Errorf("cannot emit subscription canceled event for subscription %v: %w", sub.ID, err)
	}

	w.WriteHeader(http.StatusAccepted)
	return http.StatusOK, nil
}

func (rh *RequestHandler) UnsubscribeFromDevice(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.unsubscribe(w, r, store.Type_Device)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot unsubscribe from device: %w", err), statusCode, w)
	}
}
