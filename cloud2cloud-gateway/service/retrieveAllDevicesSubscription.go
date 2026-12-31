package service

import (
	"fmt"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
)

func (rh *RequestHandler) RetrieveDevicesSubscription(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.retrieveSubscription(w, r, store.Type_Devices)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot retrieve all devices subscription: %w", err), statusCode, w)
	}
}
