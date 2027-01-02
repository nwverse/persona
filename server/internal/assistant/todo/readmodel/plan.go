package readmodel

import "time"

// Plan is what a read takes of a plan: whether it started, and its tasks. It is read-only once made, so the rows of a
// list share one.
type Plan struct {
	started bool
	items   []PlanItem
}

// PlanItem is what a read takes of one task of a plan. The zero PlanItem waits for nothing and is not queued.
type PlanItem struct {
	todoID, requestGate   string
	after                 []string
	ownerStarted, dueAuto bool
	queue                 *planQueue
}

type planQueue struct {
	reason             string
	queuedAt           time.Time
	claimed, reconnect bool
}

// NewPlan makes a plan of its tasks' facts.
func NewPlan(started bool, items []PlanItem) *Plan { return &Plan{started: started, items: items} }

// NewPlanItem makes a task of a plan: the to-do it is for, the request whose review gates it, and its prerequisites.
func NewPlanItem(todoID, requestGate string, after []string) PlanItem {
	return PlanItem{todoID: todoID, requestGate: requestGate, after: after}
}

// StartedByOwner marks a task the owner started, whose own prerequisites still hold it.
func (i PlanItem) StartedByOwner(yes bool) PlanItem {
	i.ownerStarted = yes
	return i
}

// DueByEstimate marks a task whose due date came from the plan's estimate.
func (i PlanItem) DueByEstimate(yes bool) PlanItem {
	i.dueAuto = yes
	return i
}

// Waiting puts a task in the start queue. reconnect: it waits for its computer to come back.
func (i PlanItem) Waiting(reason string, since time.Time, claimed, reconnect bool) PlanItem {
	i.queue = &planQueue{reason: reason, queuedAt: since, claimed: claimed, reconnect: reconnect}
	return i
}

// itemFor is the task for to-do id, of a plan that started.
func (p *Plan) itemFor(id string) *PlanItem {
	if p == nil || !p.started {
		return nil
	}
	for i := range p.items {
		if p.items[i].todoID == id {
			return &p.items[i]
		}
	}
	return nil
}

// ownerAfter are the prerequisites of piece's task under request root, when the owner started it.
func (p *Plan) ownerAfter(piece, root string) []string {
	if p == nil || !p.started {
		return nil
	}
	for i := range p.items {
		if it := &p.items[i]; it.todoID == piece && it.requestGate == root && it.ownerStarted {
			return it.after
		}
	}
	return nil
}
