package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/plgd-dev/hub/v2/pkg/net/grpc"
	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"google.golang.org/grpc/codes"
)

func (r RequestHandler) BatchNotifyResourceChanged(ctx context.Context, request *commands.BatchNotifyResourceChangedRequest) (*commands.BatchNotifyResourceChangedResponse, error) {
	owner, err := grpc.OwnerFromTokenMD(ctx, r.config.APIs.GRPC.Authorization.OwnerClaim)
	if err != nil {
		return nil, grpc.ForwardErrorf(codes.InvalidArgument, "cannot process batch  notify resource changed: invalid owner: %v", err)
	}
	userID, err := grpc.SubjectFromTokenMD(ctx)
	if err != nil {
		return nil, grpc.ForwardErrorf(codes.InvalidArgument, "cannot process batch  notify resource changed: invalid userID: %v", err)
	}

	var errs []error
	for _, notify := range request.GetBatch() {
		err := r.validateAccessToDeviceWithOwner(ctx, notify.GetResourceId().GetDeviceId(), owner)
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot notify resource changed %v: %w", notify.GetResourceId().ToString(), err))
			continue
		}
		err = r.notifyResourceChanged(ctx, notify, userID, owner)
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot notify resource changed %v: %w", notify.GetResourceId().ToString(), err))
		}
	}
	if len(errs) > 0 {
		return nil, grpc.ForwardErrorf(codes.InvalidArgument, "cannot process batch notify resource changed: %w", errors.Join(errs...))
	}
	auditContext := commands.NewAuditContext(userID, "", owner)
	return &commands.BatchNotifyResourceChangedResponse{
		AuditContext: auditContext,
	}, nil
}
