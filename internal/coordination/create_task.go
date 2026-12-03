package coordination

import (
	"fmt"
	"strings"
	"time"
)

func CreateTask(agent, id, title, criterion string) Mutation {
	return func(st *State, _ time.Time) (Outcome, error) {
		if _, err := st.requireAgent(agent); err != nil {
			return Outcome{}, err
		}
		for _, field := range []string{id, title, criterion} {
			if strings.TrimSpace(field) == "" || strings.ContainsAny(field, "\r\n\t") {
				return Outcome{}, fmt.Errorf("task fields must be nonempty single lines")
			}
		}
		if st.Task(id) != nil {
			return Outcome{}, fmt.Errorf("task %s already exists", id)
		}
		st.Registry.Tasks = append(st.Registry.Tasks, Task{ID: id, Title: title, Status: StatusAvailable, Dependencies: []string{}, RequiredFiles: []string{}, AcceptanceCriteria: []string{criterion}})
		return Outcome{Events: []Event{{agent, "create-task", id, title}}}, nil
	}
}
