package db

import (
	"context"
	"slices"
)

// Stores without filtered reads (including in-memory stores) expose the
// conversation history. Keep their selection behavior at the storage boundary.
type conversationPlans interface {
	TaskPlans(context.Context, string) ([]TaskPlanRow, error)
}

func HasOpenTaskPlan(ctx context.Context, st conversationPlans, conversation string) (bool, error) {
	if reader, ok := st.(interface {
		HasOpenTaskPlan(context.Context, string) (bool, error)
	}); ok {
		return reader.HasOpenTaskPlan(ctx, conversation)
	}
	rows, err := OpenTaskPlansForConversation(ctx, st, conversation)
	return len(rows) > 0, err
}

func OpenTaskPlansForConversation(ctx context.Context, st conversationPlans, conversation string) ([]TaskPlanRow, error) {
	if reader, ok := st.(interface {
		OpenTaskPlansForConversation(context.Context, string) ([]TaskPlanRow, error)
	}); ok {
		return reader.OpenTaskPlansForConversation(ctx, conversation)
	}
	return plansInState(ctx, st, conversation, "open")
}

func StartedQueuedTaskPlans(ctx context.Context, st conversationPlans, conversation string) ([]TaskPlanRow, error) {
	if reader, ok := st.(interface {
		StartedQueuedTaskPlans(context.Context, string) ([]TaskPlanRow, error)
	}); ok {
		return reader.StartedQueuedTaskPlans(ctx, conversation)
	}
	// The caller checks each task's queue, including mixed plans.
	return plansInState(ctx, st, conversation, "started")
}

func plansInState(ctx context.Context, st conversationPlans, conversation, state string) ([]TaskPlanRow, error) {
	rows, err := st.TaskPlans(ctx, conversation)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row TaskPlanRow) bool { return row.State != state }), nil
}
