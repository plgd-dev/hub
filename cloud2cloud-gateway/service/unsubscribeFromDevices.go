package service

import (
	"fmt"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
)

func (rh *RequestHandler) UnsubscribeFromDevices(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.unsubscribe(w, r, store.Type_Devices)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot unsubscribe from all devices: %w", err), statusCode, w)
	}
}
