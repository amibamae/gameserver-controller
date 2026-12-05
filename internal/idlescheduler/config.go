package idlescheduler

import (
	"errors"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
)

// ConfigureLifecycle applies the per-server policy from a controller config.
// An omitted or null idle_shutdown disables automatic shutdown. This does not
// cancel any shutdown that has already been requested.
func (s *Server) ConfigureLifecycle(lifecycle config.ServerLifecycle) error {
	var delay time.Duration
	if lifecycle.IdleShutdown != "" {
		parsed, err := time.ParseDuration(lifecycle.IdleShutdown)
		if err != nil || parsed <= 0 || parsed > 7*24*time.Hour {
			return errors.New("idle scheduler: idle_shutdown must be a positive duration up to 168h, or unset")
		}
		delay = parsed
	}
	s.IdleShutdown = delay
	s.Scaling = lifecycle.Scaling
	return nil
}
