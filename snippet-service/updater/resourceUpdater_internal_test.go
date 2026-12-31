package updater

import (
	"context"
	"testing"
	"time"

	"github.com/plgd-dev/hub/v2/pkg/log"
	"github.com/plgd-dev/hub/v2/resource-aggregate/events"
	"github.com/plgd-dev/hub/v2/snippet-service/jq"
	"github.com/stretchr/testify/require"
)

type panicEvent struct {
	eventType string
}

func (e panicEvent) Version() uint64      { return 0 }
func (e panicEvent) EventType() string    { return e.eventType }
func (e panicEvent) AggregateID() string  { return "" }
func (e panicEvent) GroupID() string      { return "" }
func (e panicEvent) IsSnapshot() bool     { return false }
func (e panicEvent) Timestamp() time.Time { return time.Time{} }
func (e panicEvent) Unmarshal(any) error  { panic("unmarshal panicked") }

func TestHandleEventRecoversPanic(t *testing.T) {
	h := &ResourceUpdater{logger: log.NewLogger(log.MakeDefaultConfig())}
	tests := []struct {
		name      string
		eventType string
	}{
		{name: "resource changed", eventType: (&events.ResourceChanged{}).EventType()},
		{name: "resource updated", eventType: (&events.ResourceUpdated{}).EventType()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			require.NotPanics(t, func() {
				err = h.handleEvent(context.Background(), panicEvent{eventType: tt.eventType})
			})
			require.ErrorContains(t, err, "unmarshal panicked")
		})
	}
}

func TestEvalJQConditionTimeBudget(t *testing.T) {
	h := &ResourceUpdater{jq: jq.Config{Timeout: 50 * time.Millisecond, EventTimeout: 120 * time.Millisecond}}
	const infinite = `last(range(infinite)) == 1`
	input := map[string]any{"value": 1}
	budget := h.jq.GetEventTimeout()
	start := time.Now()
	// each evaluation is stopped by the timeout of one expression or by the remaining budget of the event
	evaluations := 0
	for ; budget > 0 && evaluations < 10; evaluations++ {
		_, err := h.evalJQCondition(context.Background(), infinite, input, &budget)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.True(t, isUndecided(err))
	}
	require.LessOrEqual(t, budget, time.Duration(0))
	require.LessOrEqual(t, evaluations, 3)
	// the budget is spent, so no more expressions are evaluated
	_, err := h.evalJQCondition(context.Background(), `.value == 1`, input, &budget)
	require.Error(t, err)
	require.True(t, isUndecided(err))
	require.Less(t, time.Since(start), 2*time.Second)

	// a canceled evaluation is not decided
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	budget = h.jq.GetEventTimeout()
	_, err = h.evalJQCondition(canceled, infinite, input, &budget)
	require.Error(t, err)
	require.True(t, isUndecided(err))

	// content which cannot be the input of the expression is not decided
	budget = h.jq.GetEventTimeout()
	_, err = h.evalJQCondition(context.Background(), `.value == null`, map[string]any{"value": struct{}{}}, &budget)
	require.ErrorIs(t, err, jq.ErrInvalidInput)
	require.True(t, isUndecided(err))

	// an expression that fails is decided (it does not match)
	budget = h.jq.GetEventTimeout()
	_, err = h.evalJQCondition(context.Background(), `.value`, input, &budget)
	require.Error(t, err)
	require.False(t, isUndecided(err))

	// a fast expression is evaluated within the budget
	budget = h.jq.GetEventTimeout()
	ok, err := h.evalJQCondition(context.Background(), `.value == 1`, input, &budget)
	require.NoError(t, err)
	require.True(t, ok)
	require.Positive(t, budget)
}

func TestJqConfigDefaults(t *testing.T) {
	h := &ResourceUpdater{}
	require.Equal(t, jq.DefaultTimeout, h.jq.GetTimeout())
	require.Equal(t, jq.DefaultEventTimeout, h.jq.GetEventTimeout())
}
