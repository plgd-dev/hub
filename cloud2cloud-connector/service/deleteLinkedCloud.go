package service

import (
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/gorilla/mux"
)

func (rh *RequestHandler) deleteLinkedCloud(r *http.Request) (int, error) {
	owner, err := rh.getOwner(r)
	if err != nil {
		return http.StatusUnauthorized, err
	}
	linkedCloudID := mux.Vars(r)[cloudIDKey]
	linkedCloud, ok := rh.store.LoadCloud(linkedCloudID)
	if !ok {
		return http.StatusBadRequest, errors.New("not found")
	}
	if !rh.canManageLinkedCloud(owner, linkedCloud) {
		return http.StatusForbidden, errors.New("permission denied")
	}
	cloud, err := rh.store.PullOutCloud(r.Context(), linkedCloudID)
	if cloud != nil {
		// also on error: the cloud is not used anymore, even if it cannot be removed from the database
		cloud.linkedAccounts.Range(func(accountID, _ interface{}) bool {
			rh.deletePendingCommandsSubscriptions(accountID.(string))
			return true
		})
	}
	if err != nil {
		return http.StatusBadRequest, err
	}
	var wg sync.WaitGroup
	cloud.linkedAccounts.Range(func(_, accountI interface{}) bool {
		account := accountI.(*LinkedAccountData)
		wg.Add(1)
		go func() {
			defer wg.Done()
			cancelLinkedAccountSubscription(r.Context(), rh.tracerProvider, cloud.linkedCloud, account)
		}()
		return true
	})
	wg.Wait()
	return http.StatusOK, nil
}

func (rh *RequestHandler) DeleteLinkedCloud(w http.ResponseWriter, r *http.Request) {
	statusCode, err := rh.deleteLinkedCloud(r)
	if err != nil {
		logAndWriteErrorResponse(fmt.Errorf("cannot delete linked cloud: %w", err), statusCode, w)
	}
}
