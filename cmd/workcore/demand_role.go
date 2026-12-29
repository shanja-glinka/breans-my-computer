package main

import (
	"context"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/wordstat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/cmd/internal/demand"
)

// demandExecutor handles only approved private Work calls. Ordinary commands
// retain their usual executor. No project, check or agent process receives
// the registry, a copy of the project, or the environment of the host.
type demandExecutor struct {
	roletoolrun.Executor
	DataDir  string
	Registry *variables.Registry
}

// Run executes a fixed Wordstat template after the Work permission check.
func (e demandExecutor) Run(ctx context.Context, dir string, tool workrole.Tool, args map[string]string, timeout time.Duration) (workruntime.ToolRun, error) {
	if len(tool.Variables) == 0 {
		return e.Executor.Run(ctx, dir, tool, args, timeout)
	}
	template, err := tool.Argv()
	place, bound := workruntime.ToolPlaceFrom(ctx)
	if err != nil || !bound || !place.AllowsDemand() || place.Attempt.ExecutionID == "" || !clisupport.DemandTemplate(template, tool.Variables) ||
		tool.ChangesState || tool.ChecksResult || tool.ChecksBatch || tool.ImageOutputVersion != 0 || e.Registry == nil {
		return workruntime.ToolRun{}, workruntime.ErrToolCommand
	}
	var declared []roletoolexec.Argument
	for _, a := range tool.Arguments {
		declared = append(declared, roletoolexec.Argument{Name: a.Name, Required: a.Required})
	}
	argv, err := roletoolexec.Argv(template, declared, args)
	if err != nil {
		return workruntime.ToolRun{}, workruntime.ErrToolArguments
	}
	names, err := variables.DemandNames(e.Registry)
	if err != nil {
		return workruntime.ToolRun{ExitCode: 3, Output: err.Error()}, nil
	}
	values, addresses, err := e.Registry.Resolve(names)
	defer clear(values)
	if err != nil {
		return workruntime.ToolRun{ExitCode: 3, Output: "Check the computer registry or provide a Wordstat table."}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	text, err := demand.Run(ctx, e.DataDir, wordstat.WorkRequest(place.Attempt.ExecutionID), true, argv, values, addresses)
	if err != nil {
		return workruntime.ToolRun{ExitCode: 3, Output: "Wordstat could not run in isolation. Provide a Wordstat table."}, nil
	}
	if strings.HasPrefix(text, wordstat.Failure) {
		return workruntime.ToolRun{ExitCode: 3, Output: text}, nil
	}
	return workruntime.ToolRun{Output: text}, nil
}
