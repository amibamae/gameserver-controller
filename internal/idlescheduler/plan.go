package idlescheduler

import (
	"context"
	"time"

	"github.com/amibamae/gameserver-controller/internal/scalingpolicy"
)

const (
	ReasonShutdownPlanned = "shutdown_planned"
	ReasonShutdownDue     = "shutdown_due"
	ReasonNoShutdownTime  = "shutdown_window_empty"
)

// Plans are not accepted operations. Restarting the scheduler drops them;
// the next decision window can make a new decision from fresh observations.
type shutdownPlan struct {
	createdAt, idleSince time.Time
	idleDelay            time.Duration
	policy               scalingpolicy.Policy
	start, end           time.Time
}

func (p shutdownPlan) canStart(server Server, policy scalingpolicy.Policy, now time.Time) bool {
	if now.Before(p.start) || !now.Before(p.end) {
		return false
	}
	return p.createdAt.Equal(server.CreatedAt) && p.idleSince.Equal(server.Idle.IdleSince) &&
		p.idleDelay == server.IdleShutdown && p.policy == policy
}

func (s *Scheduler) evaluatePolicy(ctx context.Context, server Server, now time.Time, policy scalingpolicy.Policy, prior shutdownPlan) Outcome {
	if prior.canStart(server, policy, now) {
		outcome := s.request(ctx, server, now, prior.end, ReasonShutdownDue)
		if outcome.Err != nil {
			s.planned[server.ID] = prior
		}
		return outcome
	}
	decision := policy.ScaleDown(server.CreatedAt, now, server.Idle.IdleSince, server.IdleShutdown)
	if !decision.Allowed {
		return Outcome{ServerID: server.ID, Reason: decision.Reason, NotBefore: decision.NotBefore}
	}
	if !policy.BillingAware {
		return s.request(ctx, server, now, time.Time{}, decision.Reason)
	}
	return s.planShutdown(server, now, policy)
}

func (s *Scheduler) planShutdown(server Server, now time.Time, policy scalingpolicy.Policy) Outcome {
	runway := policy.BillingIncrement - policy.WindowEnd
	if runway <= 0 {
		return Outcome{ServerID: server.ID, Reason: ReasonNoShutdownTime}
	}
	_, start := policy.Window(server.CreatedAt, now)
	s.planned[server.ID] = shutdownPlan{
		createdAt: server.CreatedAt, idleSince: server.Idle.IdleSince, idleDelay: server.IdleShutdown,
		policy: policy, start: start, end: start.Add(runway),
	}
	return Outcome{ServerID: server.ID, Reason: ReasonShutdownPlanned, NotBefore: start}
}
