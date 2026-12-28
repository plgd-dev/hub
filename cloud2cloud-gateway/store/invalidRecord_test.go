package store_test

import (
	"errors"
	"testing"

	"github.com/plgd-dev/hub/v2/cloud2cloud-gateway/store"
	"github.com/stretchr/testify/require"
)

func TestInvalidRecordError(t *testing.T) {
	decodeErr := errors.New("cannot decode")
	err := error(&store.InvalidRecordError{ID: "id", Err: decodeErr})
	require.ErrorIs(t, err, store.ErrInvalidRecord)
	require.ErrorIs(t, err, decodeErr)
	require.Contains(t, err.Error(), "id")
	require.Contains(t, err.Error(), decodeErr.Error())
	require.NotErrorIs(t, errors.New("other"), store.ErrInvalidRecord)
}
