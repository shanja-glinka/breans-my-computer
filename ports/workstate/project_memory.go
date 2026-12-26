package workstate

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type projectReadKey struct{}

// ProjectRead requests a read inside a single transition, after receipt lookup and before the domain command.
type ProjectRead struct {
	WorkID  string
	NowMs   int64
	Receive func(work.ProjectMemoryInput)
}

// WithProjectRead scopes a confirmed personal Work to the transaction about to run.
func WithProjectRead(ctx context.Context, read ProjectRead) context.Context {
	return context.WithValue(ctx, projectReadKey{}, read)
}

// ProjectReadFor returns the read only for the Work the caller authorized.
func ProjectReadFor(ctx context.Context, workID string) (ProjectRead, bool) {
	read, ok := ctx.Value(projectReadKey{}).(ProjectRead)
	return read, ok && read.WorkID == workID && read.NowMs > 0 && read.Receive != nil
}
