package store

import (
	"context"
	"fmt"

	"github.com/plgd-dev/hub/v2/pkg/security/oauth2"
)

type LinkedCloudsHandler struct {
	LinkedClouds []LinkedCloud
}

func (h *LinkedCloudsHandler) Handle(ctx context.Context, iter LinkedCloudIter) (err error) {
	for {
		var s LinkedCloud
		if !iter.Next(ctx, &s) {
			break
		}
		h.LinkedClouds = append(h.LinkedClouds, s)
	}
	return iter.Err()
}

type LinkedAccountDataFlags uint8

const (
	// OAuth Access Token of the origin cloud has been obtained
	linkedAccountState_PROVISIONED_ORIGIN_CLOUD LinkedAccountDataFlags = 1 << iota
	// OAuth Access Token of the target cloud has been obtained
	linkedAccountState_PROVISIONED_TARGET_CLOUD_ACCOUNT
)

type LinkedAccountData struct {
	OriginCloud oauth2.Token
	TargetCloud oauth2.Token
	State       LinkedAccountDataFlags
}

// Create linked data with existing origin cloud and target cloud account
func MakeLinkedAccountData(originCloud, targetCloud oauth2.Token) LinkedAccountData {
	return LinkedAccountData{
		OriginCloud: originCloud,
		TargetCloud: targetCloud,
		State:       linkedAccountState_PROVISIONED_ORIGIN_CLOUD | linkedAccountState_PROVISIONED_TARGET_CLOUD_ACCOUNT,
	}
}

func (d LinkedAccountData) HasOrigin() bool {
	return d.State&linkedAccountState_PROVISIONED_ORIGIN_CLOUD != 0
}

func (d LinkedAccountData) SetOrigin(originCloud oauth2.Token) LinkedAccountData {
	d.OriginCloud = originCloud
	d.State |= linkedAccountState_PROVISIONED_ORIGIN_CLOUD
	return d
}

func (d LinkedAccountData) Origin() oauth2.Token {
	return d.OriginCloud
}

func (d LinkedAccountData) HasTarget() bool {
	return d.State&linkedAccountState_PROVISIONED_TARGET_CLOUD_ACCOUNT != 0
}

func (d LinkedAccountData) SetTarget(targetCloud oauth2.Token) LinkedAccountData {
	d.TargetCloud = targetCloud
	d.State |= linkedAccountState_PROVISIONED_TARGET_CLOUD_ACCOUNT
	return d
}

func (d LinkedAccountData) Target() oauth2.Token {
	return d.TargetCloud
}

type LinkedAccount struct {
	ID            string `bson:"_id"`
	LinkedCloudID string `bson:"linkedcloudid"`
	UserID        string
	Data          LinkedAccountData
}

// String returns a description of the linked account without tokens, so the tokens are never written to logs.
func (l LinkedAccount) String() string {
	return fmt.Sprintf("LinkedAccount(ID: %v, LinkedCloudID: %v, UserID: %v)", l.ID, l.LinkedCloudID, l.UserID)
}

// GoString hides tokens also for the %#v verb.
func (l LinkedAccount) GoString() string {
	return l.String()
}

// String hides the tokens of the linked account data.
func (d LinkedAccountData) String() string {
	return fmt.Sprintf("LinkedAccountData(State: %v)", d.State)
}

// GoString hides tokens also for the %#v verb.
func (d LinkedAccountData) GoString() string {
	return d.String()
}
