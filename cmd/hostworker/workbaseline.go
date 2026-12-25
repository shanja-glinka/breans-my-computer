package main

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// workBaseline is what HOST_WORK_EXPERIMENT_BASELINE (config.HostWorkerConfig.WorkExperimentBaseline) makes of the host: the reader of the CLI journals
// the host keeps task sessions with (nil: no work_task_session_v1) and whether it withholds work_handoff_v1. It is EXPERIMENTAL and exists for the
// comparison P9 of IMPL-072 only. An unknown name is an error, not a silent default (fail closed).
func workBaseline(name string) (journals ports.SessionJournals, withholdHandoff bool, err error) {
	switch name {
	case "":
		return worksession.Journals{}, false, nil
	case config.WorkBaselineNoTaskSession:
		return nil, false, nil
	case config.WorkBaselineNoHandoff:
		return nil, true, nil
	}
	return nil, false, fmt.Errorf("HOST_WORK_EXPERIMENT_BASELINE %q is unknown", name)
}
