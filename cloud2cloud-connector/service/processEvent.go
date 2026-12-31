package service

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
)

// checkEventTimestamp checks that the event was sent recently, as the receiver of an event must check it.
func checkEventTimestamp(timestamp, now time.Time, maxAge time.Duration) error {
	if d := now.Sub(timestamp); d > maxAge || d < -maxAge {
		return fmt.Errorf("event timestamp %v is not within %v of the current time", timestamp.UTC(), maxAge)
	}
	return nil
}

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
	// the timestamp is signed: an event recorded earlier cannot be sent again after maxEventAge
	if err = checkEventTimestamp(header.EventTimestamp, time.Now(), rh.maxEventAge); err != nil {
		return http.StatusBadRequest, err
	}

	// the subscription is resolved from the headers, so the body of an unknown subscription is never read
	subData, pending, err := rh.subManager.lookupSubscriptionData(header.ID, header.CorrelationID)
	if err != nil {
		return http.StatusGone, err
	}

	body, statusCode, err := readBody(w, r, rh.maxRequestBodySize)
	if err != nil {
		return statusCode, err
	}
	if !verifyEventSignature(subData.subscription.SigningSecret, header, body) {
		return http.StatusBadRequest, errors.New("invalid event signature")
	}
	if pending {
		// the ID of a pending subscription is stored only after its first event is verified
		subData, err = rh.subManager.bindSubscription(subData, header.ID, header.CorrelationID)
		if err != nil {
			return http.StatusGone, err
		}
	} else if err = rh.subManager.confirmSubscription(subData); err != nil {
		return http.StatusGone, err
	}

	return rh.subManager.handleEvent(r.Context(), header, subData, body)
}

func (rh *RequestHandler) ProcessEvent(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.notifyLinkedAccount(w, r)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot notify linked accounts: %w", err), statusCode, w)
	}
}
