package loadadmit

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/i18n"
)

// TaskLines are the machine-level lines of one start: the limits it starts under, the computer's current facts, and what
// the manager already let start there, which the facts may not show yet.
type TaskLines struct {
	machine string
	facts   ResourceFacts
	lim     admissionline.TaskLimits
	claims  int
	starts  *Reservations
	loads   *LoadHistory
	now     time.Time
}

// NewTaskLines are the lines of a start under lim on machine, whose readings at now are facts. claims are the starts
// admitted and not linked yet.
func NewTaskLines(machine string, facts ResourceFacts, lim admissionline.TaskLimits, claims int, starts *Reservations,
	loads *LoadHistory, now time.Time) TaskLines {
	return TaskLines{machine: machine, facts: facts, lim: lim, claims: claims, starts: starts, loads: loads, now: now}
}

// Violations are the lines that refuse the start, in the order they are told. working counts the computer's working
// sessions in the fleet's snapshot, which hasWorking says exists.
func (l TaskLines) Violations(working int, hasWorking bool) []Violation {
	f, lim := l.facts, l.lim
	// Memory uses the measured available sample plus warm-up reservations for starts it cannot see yet. The process
	// line counts working sessions from the fleet snapshot when one exists, not idle runtime processes.
	memory := NewMemoryPolicy(lim.MinMemory(), lim.Workload(), lim.SessionMemoryBytes(), l.starts.Memory(l.machine, l.now),
		l.claims, ExternalFromFacts(f, lim.ExternalSignals(), l.now)).WithAdaptivePlacement(lim.AdaptivePlacement())
	out := CoreViolations(f, lim.MinMemory(), lim.MaxProcs(), lim.LoadPerCore(), lim.MaxSwap(), l.claims, working, hasWorking, memory)
	// The health line (#20496): a problem the node would refuse every start for (a full disk holding Persona's data or
	// the home directory, processes or open files at their limit) waits or moves the task here instead.
	for _, pr := range f.Problems() {
		if key := admissionline.ProblemKeys[pr.Kind]; key != "" && pr.RefusesStarts() { // a newer node's kind: its own refusal
			out = append(out, violation(key, apierr.MachineProblemArgs(pr)))
		}
	}
	out = append(out, DiskViolations(f, lim.MinFreeDisk())...)
	// A full runtime pool makes the start wait at the gateway instead of queueing behind a busy runtime; a flexible
	// task may move to another eligible machine.
	out = append(out, PoolViolations(f.Pools(), lim.Launcher())...)
	if lim.Dynamic() == admissionline.DynamicSlotsOn && l.Slots(memory.ExternalReading()).Total() < 1 {
		out = append(out, violation("assistant-tasks.admission_slots", i18n.Args{"workload": cmp.Or(lim.Workload(), WorkloadStandard)}))
	}
	return out
}

// Slots evaluates headroom from the current facts plus recent-start and claim reservations.
func (l TaskLines) Slots(resolved ...ExternalReading) Result {
	f, lim := l.facts, l.lim
	budget := EffectiveSessionBudget(lim.Workload(), lim.SessionMemoryBytes(), lim.AdaptivePlacement(), f.MemTotal())
	reserved := ReservedMemory(l.starts.Memory(l.machine, l.now), l.claims, budget)
	var samples []float64
	if f.Load1() != nil {
		samples = l.loads.Observe(l.machine, f.SampleT(), *f.Load1())
	}
	return Evaluate(SlotInput(f, lim.Workload(), lim.MinMemory(), reserved, lim.MaxSwap(), samples).
		WithSessionMemory(lim.SessionMemoryBytes()).WithAdaptivePlacement(lim.AdaptivePlacement()).
		WithExternalReading(ExternalReadingFromFacts(f, lim.ExternalSignals(), l.now, resolved...)))
}
