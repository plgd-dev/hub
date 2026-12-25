package service

import (
	"fmt"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
)

func (rh *RequestHandler) retrieveSubscription(w http.ResponseWriter, r *http.Request, typ store.Type) (int, error) {
	sub, code, err := rh.loadSubscription(r, typ)
	if err != nil {
		return code, err
	}

	err = jsonResponseWriterEncoder(w, events.SubscriptionResponse{
		SubscriptionID: sub.ID,
	}, http.StatusOK)
	if err != nil {
		return http.StatusBadRequest, fmt.Errorf("cannot write response: %w", err)
	}

	return http.StatusOK, nil
}

func (rh *RequestHandler) RetrieveResourceSubscription(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.retrieveSubscription(w, r, store.Type_Resource)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot retrieve resource subscription: %w", err), statusCode, w)
	}
}
