// Package wordstat reads demand statistics from the Yandex Search API v2.
// Each lookup is a single billable operation. No redirects or automatic
// retries are allowed, and upstream diagnostics never reach the caller.
package wordstat
