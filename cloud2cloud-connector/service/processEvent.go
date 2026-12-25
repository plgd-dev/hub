package service

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
)

// readBody reads the whole body of the request, but at most maxBodySize bytes.
func readBody(w http.ResponseWriter, r *http.Request, maxBodySize int64) ([]byte, int, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodySize))
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("body exceeds the limit of %v bytes", maxBytesErr.Limit)
		}
		return nil, http.StatusBadRequest, fmt.Errorf("cannot read body: %w", err)
	}
	return body, http.StatusOK, nil
}

func (rh *RequestHandler) notifyLinkedAccount(w http.ResponseWriter, r *http.Request) (int, error) {
	header, err := events.ParseEventHeader(r)
	if err != nil {
		return http.StatusGone, err
	}

	// the subscription is resolved from the headers, so the body of an unknown subscription is never read
	subData, err := rh.subManager.getSubscriptionData(header.ID, header.CorrelationID)
	if err != nil {
		return http.StatusGone, err
	}

	body, statusCode, err := readBody(w, r, rh.maxRequestBodySize)
	if err != nil {
		return statusCode, err
	}

	return rh.subManager.handleEvent(r.Context(), header, subData, body)
}

func (rh *RequestHandler) ProcessEvent(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.notifyLinkedAccount(w, r)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot notify linked accounts: %w", err), statusCode, w)
	}
}
