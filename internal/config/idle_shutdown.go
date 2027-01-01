package config

import (
	"errors"
	"time"
)

const defaultIdleShutdownDelay = 15 * time.Minute

// IdleShutdownDelay resolves the idle policy for one server. Zero is returned
// without an error only when the operator has explicitly chosen disabled.
func (l ServerLifecycle) IdleShutdownDelay() (time.Duration, error) {
	switch l.IdleShutdown {
	case "":
		return defaultIdleShutdownDelay, nil
	case "disabled":
		return 0, nil
	}
	delay, err := time.ParseDuration(l.IdleShutdown)
	if err != nil || delay <= 0 || delay > 7*24*time.Hour {
		return 0, errors.New("must be greater than zero and no more than 168h")
	}
	return delay, nil
}
