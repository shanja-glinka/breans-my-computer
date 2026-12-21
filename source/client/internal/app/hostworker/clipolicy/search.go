// Package clipolicy carries host-only decisions into a provider launch.
package clipolicy

import "context"

type webSearchKey struct{}

// WithWebSearch permits public WebSearch for one launch under the host's dispatch policy.
func WithWebSearch(ctx context.Context) context.Context {
	return context.WithValue(ctx, webSearchKey{}, true)
}

// WebSearchAllowed reports the host's explicit permission for public search.
func WebSearchAllowed(ctx context.Context) bool {
	allowed, _ := ctx.Value(webSearchKey{}).(bool)
	return allowed
}
