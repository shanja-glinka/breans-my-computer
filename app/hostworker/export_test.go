package hostworker

// PauseWorkProbePublish makes every Work probe call f right before it publishes its result.
func (w *Worker) PauseWorkProbePublish(f func(executor string)) { w.probePublishHook = f }
