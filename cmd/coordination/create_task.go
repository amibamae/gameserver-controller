package main

import "github.com/amibamae/gameserver-controller/internal/coordination"

func cmdCreateTask(c *cli, args []string) error {
	o := c.newOptions("create-task", true).withAgent()
	id := o.fs.String("task-id", "", "unique task ID")
	title := o.fs.String("title", "", "task title")
	criterion := o.fs.String("acceptance", "", "observable acceptance criterion")
	agent, err := o.parseWithAgent(args, required{"task-id", id}, required{"title", title}, required{"acceptance", criterion})
	if err != nil {
		return err
	}
	return o.apply(coordination.CreateTask(agent, *id, *title, *criterion))
}
