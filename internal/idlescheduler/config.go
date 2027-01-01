package idlescheduler

import (
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/config"
)

// ConfigureLifecycle applies the per-server policy from a controller config.
// Disabling idle shutdown does not cancel an already accepted shutdown.
func (s *Server) ConfigureLifecycle(lifecycle config.ServerLifecycle) error {
	delay, err := lifecycle.IdleShutdownDelay()
	if err != nil {
		return fmt.Errorf("idle scheduler: idle_shutdown %w", err)
	}
	s.IdleShutdown = delay
	s.Scaling = lifecycle.Scaling
	return nil
}
