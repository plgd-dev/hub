package service

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/events"
	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
	"github.com/plgd-dev/kit/v2/codec/json"
)

func writeJson(w http.ResponseWriter, v interface{}) error {
	data, err := json.Encode(v)
	if err != nil {
		return err
	}
	w.Header().Set(events.ContentTypeKey, "application/json")
	_, err = w.Write(data)
	if err != nil {
		return err
	}
	return nil
}

func (rh *RequestHandler) addLinkedCloud(w http.ResponseWriter, r *http.Request) (int, error) {
	owner, err := rh.getOwner(r)
	if err != nil {
		return http.StatusUnauthorized, err
	}
	if !rh.canAddLinkedCloud(owner) {
		return http.StatusForbidden, errors.New("permission denied")
	}
	body, statusCode, err := readBody(w, r, rh.maxRequestBodySize)
	if err != nil {
		return statusCode, err
	}
	var l store.LinkedCloud
	err = json.Decode(body, &l)
	if err != nil {
		return http.StatusBadRequest, fmt.Errorf("cannot decode body: %w", err)
	}
	l.OwnerID = owner
	uuid, err1 := uuid.NewRandom()
	if err1 != nil {
		return http.StatusBadRequest, fmt.Errorf("cannot generate uuid: %w", err1)
	}
	l.ID = uuid.String()
	l, _, err = rh.store.LoadOrCreateCloud(r.Context(), l)
	if err != nil {
		return http.StatusBadRequest, err
	}
	err = writeJson(w, l.WithoutSecrets())
	if err != nil {
		return http.StatusInternalServerError, err
	}
	return http.StatusOK, nil
}

func (rh *RequestHandler) AddLinkedCloud(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.addLinkedCloud(w, r)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot add linked cloud: %w", err), statusCode, w)
	}
}
