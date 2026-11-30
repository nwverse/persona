package agentlistview

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Grouping is a grouping as agentlistview knows it: repo, space, todo, state, machine, app, recent or direction.
// The zero Grouping is no grouping; only its constructors make one, and Accept raises a defect on it.
type Grouping struct{ grouping uint8 }

// GroupingRepo is the repo grouping.
func GroupingRepo() Grouping { return Grouping{grouping: 1} }

// GroupingSpace is the space grouping.
func GroupingSpace() Grouping { return Grouping{grouping: 2} }

// GroupingTodo is the todo grouping.
func GroupingTodo() Grouping { return Grouping{grouping: 3} }

// GroupingState is the state grouping.
func GroupingState() Grouping { return Grouping{grouping: 4} }

// GroupingMachine is the machine grouping.
func GroupingMachine() Grouping { return Grouping{grouping: 5} }

// GroupingApp is the app grouping.
func GroupingApp() Grouping { return Grouping{grouping: 6} }

// GroupingRecent is the recent grouping.
func GroupingRecent() Grouping { return Grouping{grouping: 7} }

// GroupingDirection is the direction grouping.
func GroupingDirection() Grouping { return Grouping{grouping: 8} }

// GroupingVisitor is told which grouping it is.
type GroupingVisitor interface {
	VisitRepo()
	VisitSpace()
	VisitTodo()
	VisitState()
	VisitMachine()
	VisitApp()
	VisitRecent()
	VisitDirection()
}

// Accept tells v which grouping it is; the zero Grouping is a defect.
func (g Grouping) Accept(v GroupingVisitor) {
	switch g.grouping {
	case 1:
		v.VisitRepo()
	case 2:
		v.VisitSpace()
	case 3:
		v.VisitTodo()
	case 4:
		v.VisitState()
	case 5:
		v.VisitMachine()
	case 6:
		v.VisitApp()
	case 7:
		v.VisitRecent()
	case 8:
		v.VisitDirection()
	default:
		defect.Raise("agentlistview.Grouping.Accept", "the zero Grouping")
	}
}

// Order is an order as agentlistview knows it: priority, updated or structural. The zero Order is no order; only its
// constructors make one, and Accept raises a defect on it.
type Order struct{ order uint8 }

// OrderPriority is the priority order.
func OrderPriority() Order { return Order{order: 1} }

// OrderUpdated is the updated order.
func OrderUpdated() Order { return Order{order: 2} }

// OrderStructural is the structural order.
func OrderStructural() Order { return Order{order: 3} }

// OrderVisitor is told which order it is.
type OrderVisitor interface {
	VisitPriority()
	VisitUpdated()
	VisitStructural()
}

// Accept tells v which order it is; the zero Order is a defect.
func (o Order) Accept(v OrderVisitor) {
	switch o.order {
	case 1:
		v.VisitPriority()
	case 2:
		v.VisitUpdated()
	case 3:
		v.VisitStructural()
	default:
		defect.Raise("agentlistview.Order.Accept", "the zero Order")
	}
}
