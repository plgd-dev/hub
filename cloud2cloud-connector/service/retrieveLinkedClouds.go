package service

import (
	"fmt"
	"net/http"

	"github.com/plgd-dev/hub/v2/cloud2cloud-connector/store"
)

func (rh *RequestHandler) retrieveLinkedClouds(w http.ResponseWriter, r *http.Request) (int, error) {
	owner, err := rh.getOwner(r)
	if err != nil {
		return http.StatusUnauthorized, err
	}
	isAdministrator := rh.isAdministrator(owner)
	filter := func(linkedAccount store.LinkedAccount) bool {
		return isAdministrator || linkedAccount.UserID == owner
	}
	if err := writeJson(w, rh.store.Dump(filter)); err != nil {
		return http.StatusInternalServerError, err
	}
	return http.StatusOK, nil
}

func (rh *RequestHandler) RetrieveLinkedClouds(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.retrieveLinkedClouds(w, r)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot retrieve linked clouds: %w", err), statusCode, w)
	}
}
