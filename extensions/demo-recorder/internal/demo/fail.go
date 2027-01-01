package demo

import (
	"errors"
	"fmt"
)

// Exit codes of the program. Every failure is non-zero, so a caller never mistakes a broken recording for a good one.
const (
	exitInternal = 1
	exitScript   = 2 // the script or the command line is wrong
	exitEnv      = 3 // this computer is not ready: browser, font, disk
	exitStep     = 4 // a step failed
	exitCheck    = 5 // the finished video did not pass its own check
)

// Failure is an error the user can act on. Step is one-based; zero means no step was running.
type Failure struct {
	Code string `json:"code"`
	Step int    `json:"step,omitempty"`
	Msg  string `json:"message"`
	Hint string `json:"hint,omitempty"`
	Exit int    `json:"-"`
}

func (f *Failure) Error() string {
	s := f.Msg
	if f.Step > 0 {
		s = fmt.Sprintf("第 %d 步：%s", f.Step, f.Msg)
	}
	if f.Hint != "" {
		s += "\n怎么办：" + f.Hint
	}
	return s
}

func fail(exit int, code, format string, args ...any) *Failure {
	return &Failure{Exit: exit, Code: code, Msg: fmt.Sprintf(format, args...)}
}

func (f *Failure) hint(format string, args ...any) *Failure {
	f.Hint = fmt.Sprintf(format, args...)
	return f
}

// atStep names the step on a failure that does not have one yet.
func atStep(err error, step int) error {
	if err == nil {
		return nil
	}
	var f *Failure
	if errors.As(err, &f) {
		g := *f
		if g.Step == 0 {
			g.Step = step
		}
		if g.Exit == exitInternal {
			g.Exit = exitStep
		}
		return &g
	}
	g := fail(exitStep, "step_failed", "%v", err)
	g.Step = step
	return g
}
