package main

import (
	"sync"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func observeCLIProcess(cfg *processhost.Config, p ports.Process, wrapped bool) {
	if p.Lifecycle == nil || p.OutputClass == nil {
		return
	}
	started := sync.OnceFunc(p.Lifecycle.Started)
	if !wrapped {
		cfg.Started = started
	}
	cfg.StdoutLine = func(line []byte) bool {
		record, output := p.OutputClass(line)
		// A launcher may refuse before starting a CLI. The first provider record proves the CLI ran.
		if record {
			started()
		}
		if output {
			p.Lifecycle.FirstOutput()
		}
		return !output
	}
}
