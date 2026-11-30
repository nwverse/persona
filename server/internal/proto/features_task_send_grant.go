package proto

// FeatureTaskSendGrant advertises DELETE /api/v1/assistant/tasks/{id}/send-grant: the hub relays the removal of a
// routine's own send grant (#18642, docs/assistant/unified-entry.md "A scheduled task's own send grant"). The apps offer
// Remove on that grant only with it: an older hub has no route for the removal.
const FeatureTaskSendGrant = "task_send_grant"

func init() { Features = append(Features, FeatureTaskSendGrant) }
