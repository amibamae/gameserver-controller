package coordination

import (
	"fmt"
	"time"
)

// MarkRetired records retirement once the agent no longer holds work.
// Claims and reservations must be resolved by their existing commands.
func MarkRetired(agent string) Mutation {
	return func(st *State, now time.Time) (Outcome, error) {
		a, err := st.requireAgent(agent)
		if err != nil {
			return Outcome{}, err
		}
		if err := st.checkRetirementOwnership(agent); err != nil {
			return Outcome{}, err
		}
		a.CurrentTask = nil
		a.Status = AgentRetired
		// Older writers decode state strictly. The timestamp makes them refuse
		// the record instead of overwriting the retirement with an active claim.
		a.RetiredAt = formatTime(now)
		return Outcome{Events: []Event{{agent, "retire", agent, a.Name}}}, nil
	}
}

func (s *State) checkRetirementOwnership(agent string) error {
	for i := range s.Registry.Tasks {
		task := &s.Registry.Tasks[i]
		if isHeld(task) && deref(task.AssignedTo) == agent {
			return fmt.Errorf("release, hand off, or reconcile task %s before retiring agent %q", task.ID, agent)
		}
	}
	for _, reservation := range s.Files.CurrentOwners {
		if reservation.Agent == agent {
			return fmt.Errorf("reconcile file reservations before retiring agent %q", agent)
		}
	}
	return nil
}

func (s *State) retiredRegistration(r Registration) string {
	for _, a := range s.Agents.Agents {
		if a.Status != AgentRetired {
			continue
		}
		if r.ID == a.ID || (r.SessionID != "" && r.SessionID == a.SessionID) {
			return a.ID
		}
	}
	return ""
}
