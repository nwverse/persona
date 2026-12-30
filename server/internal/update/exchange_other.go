//go:build !linux && !darwin

package update

import "errors"

func exchange(_, _ string) error { return errors.ErrUnsupported }
