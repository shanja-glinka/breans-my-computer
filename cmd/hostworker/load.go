package main

import (
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/hostmeter"
)

// machineLoad measures the machine of this worker and the disk that holds folder.
func machineLoad(folder string) func() orch.WorkerLoad {
	meter := &hostmeter.Meter{}
	return func() orch.WorkerLoad {
		machine, disk := meter.Read(time.Now().UTC()), hostmeter.Disk(folder)
		return orch.WorkerLoad{CPUPercent: machine.CPUPercent, MemoryTotal: machine.MemoryTotal, MemoryAvailable: machine.MemoryAvailable, DiskTotal: disk.TotalBytes, DiskAvailable: disk.AvailableBytes}
	}
}
