package ports

import "context"

// ToolGroupStarted is told the process group a program of a tool was started in, at once after the start and before the program is
// awaited: the caller keeps it, so a computer that stops during the run still knows which group to look for after the restart
// (IMPL-072 A6.6). An error means the group could not be kept: the run stops the program and its group at once, while the leader is
// not collected, and returns the error.
type ToolGroupStarted func(pgid int) error

type toolGroupStartedKey struct{}

// WithToolGroupStarted returns a context whose runs of a program tell fn the process group they started.
func WithToolGroupStarted(ctx context.Context, fn ToolGroupStarted) context.Context {
	return context.WithValue(ctx, toolGroupStartedKey{}, fn)
}

// ToolGroupStartedFrom returns the function a context carries, or nil.
func ToolGroupStartedFrom(ctx context.Context) ToolGroupStarted {
	fn, _ := ctx.Value(toolGroupStartedKey{}).(ToolGroupStarted)
	return fn
}
