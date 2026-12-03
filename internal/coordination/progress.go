package coordination

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Update records progress on agent's live claim on task and counts as a
// heartbeat. With unblock it also returns a blocked task to claimed.
func Update(agent, task, progress string, unblock bool) Mutation {
	return func(st *State, now time.Time) (Outcome, error) {
		a, t, err := liveClaim(st, agent, task, now)
		if err != nil {
			return Outcome{}, err
		}
		if unblock && t.Status != StatusBlocked {
			return Outcome{}, fmt.Errorf("task %s is not blocked", task)
		}
		events := []Event{{agent, "update", task, progress}}
		if unblock {
			events = append(events, Event{agent, "unblock", task, "cleared blocker: " + t.BlockedReason})
			t.Status = StatusClaimed
			t.BlockedReason = ""
		}
		t.Progress = progress
		t.ProgressAt = formatTime(now)
		st.refreshClaim(t, a, now)
		return Outcome{Events: events}, nil
	}
}

// Block marks agent's live claim on task blocked. The claim stays with the
// agent and the call counts as a heartbeat.
func Block(agent, task, reason string) Mutation {
	return func(st *State, now time.Time) (Outcome, error) {
		a, t, err := liveClaim(st, agent, task, now)
		if err != nil {
			return Outcome{}, err
		}
		t.Status = StatusBlocked
		t.BlockedReason = reason
		st.refreshClaim(t, a, now)
		return Outcome{Events: []Event{{agent, "block", task, reason}}}, nil
	}
}

func liveClaim(st *State, agent, task string, now time.Time) (*Agent, *Task, error) {
	a, err := st.requireAgent(agent)
	if err != nil {
		return nil, nil, err
	}
	t, err := st.requireTask(task)
	if err != nil {
		return nil, nil, err
	}
	if err := requireLiveOwner(t, agent, now); err != nil {
		return nil, nil, err
	}
	return a, t, nil
}

// Registration describes an agent registering itself. An empty ID reuses
// the agent registered with the same SessionID, or allocates the next free
// agent-N.
type Registration struct {
	ID           string
	Name         string
	Role         string
	SessionID    string
	Version      string
	Worktree     string
	Capabilities []string
}

// Register adds or refreshes an agent. Its note names the agent's ID. Retired agents cannot re-register.
func Register(r Registration) Mutation {
	return func(st *State, now time.Time) (Outcome, error) {
		if strings.TrimSpace(r.Name) == "" {
			return Outcome{}, fmt.Errorf("agent name must not be empty")
		}
		// Prevent retired agents from re-registering with a new name
		a := st.Agent(r.ID)
		if a != nil && deref(&a.Status) == AgentRetired {
			return Outcome{}, fmt.Errorf("agent %q is retired and cannot re-register", r.ID)
		}
		a, action := st.registrationTarget(r, now)
		r.apply(a)
		touchAgent(a, now)
		if a.Status == AgentIdle {
			a.Status = AgentAvailable
		}
		detail := fmt.Sprintf("%s (session %s, version %s)", a.Name, orDash(a.SessionID), orDash(a.Version))
		return Outcome{Events: []Event{{a.ID, action, a.ID, detail}}, Notes: []string{"agent id: " + a.ID}}, nil
	}
}

// markRetired changes an agent's status to retired. Only the agent ID must be registered.
// It clears the agent's current task claim and releases their reservations before setting retired status.
func MarkRetired(agentID string) Mutation {
	return func(st *State, now time.Time) (Outcome, error) {
		a, err := st.requireAgent(agentID)
		if err != nil {
			return Outcome{}, err
		}

		// Check if the agent has a live claim and release it (skip completed tasks).
		// We use index-based iteration to modify slice elements in place. Using range over
		// a slice gives copies, not pointers, so we need index-based iteration with &[]
		for i := range st.Registry.Tasks {
			t := &st.Registry.Tasks[i] // Pointer to actual element, not copy
			if t.Status == StatusCompleted || deref(t.AssignedTo) != agentID {
				continue
			}

			// Agent has a live claim - clear it by setting task to available
			t.Status = StatusAvailable
			t.AssignedTo = strPtr("")
			t.Progress = ""
			t.ProgressAt = ""
			t.ExpiresAt = strPtr("")

			// Release this agent's reservations for any files in this task
			for pattern, r := range st.Files.CurrentOwners {
				if r.Task == t.ID && r.Agent == a.ID {
					delete(st.Files.CurrentOwners, pattern)
				}
			}
		}

		st.releaseReservations(a.ID)
		touchAgent(a, now)
		a.Status = AgentRetired
		return Outcome{Events: []Event{{a.ID, "retired", a.ID, a.Name}}}, nil
	}
}

// releaseReservations removes all reservations held by agent while preserving
// other agents' reservations. We collect keys to delete first, then rebuild the
// map from remaining entries to avoid modifying a map during iteration.
func (s *State) releaseReservations(agent string) {
	// Collect all current reservation keys
	keys := make([]string, 0, len(s.Files.CurrentOwners))
	for key := range s.Files.CurrentOwners {
		keys = append(keys, key)
	}

	// Delete only the retiring agent's reservations
	for _, key := range keys {
		r := s.Files.CurrentOwners[key]
		if r.Agent == agent {
			delete(s.Files.CurrentOwners, key)
		}
	}
}

func (s *State) registrationTarget(r Registration, now time.Time) (*Agent, string) {
	if a := s.findRegistered(r); a != nil {
		return a, "re-register"
	}
	id := r.ID
	if id == "" {
		id = s.nextAgentID()
	}
	s.Agents.Agents = append(s.Agents.Agents, Agent{
		ID: id, Role: "implementation", Capabilities: []string{},
		Status: AgentAvailable, RegisteredAt: formatTime(now),
	})
	return &s.Agents.Agents[len(s.Agents.Agents)-1], "register"
}

func (s *State) findRegistered(r Registration) *Agent {
	if r.ID != "" {
		return s.Agent(r.ID)
	}
	if r.SessionID == "" {
		return nil
	}
	for i := range s.Agents.Agents {
		if s.Agents.Agents[i].SessionID == r.SessionID {
			return &s.Agents.Agents[i]
		}
	}
	return nil
}

func (s *State) nextAgentID() string {
	highest := 0
	for _, a := range s.Agents.Agents {
		n, err := strconv.Atoi(strings.TrimPrefix(a.ID, "agent-"))
		if err == nil && n > highest {
			highest = n
		}
	}
	return fmt.Sprintf("agent-%d", highest+1)
}

// apply copies the fields the registration sets onto a.
func (r Registration) apply(a *Agent) {
	a.Name = r.Name
	setIfGiven(&a.Role, r.Role)
	setIfGiven(&a.SessionID, r.SessionID)
	setIfGiven(&a.Version, r.Version)
	if r.Worktree != "" {
		a.Worktree = strPtr(r.Worktree)
	}
	if r.Capabilities != nil {
		a.Capabilities = r.Capabilities
	}
}

func setIfGiven(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
