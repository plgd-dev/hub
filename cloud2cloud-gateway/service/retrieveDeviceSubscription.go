package service

import (
	"fmt"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
)

func (rh *RequestHandler) RetrieveDeviceSubscription(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.retrieveSubscription(w, r, store.Type_Device)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot retrieve device subscription: %w", err), statusCode, w)
	}
}
