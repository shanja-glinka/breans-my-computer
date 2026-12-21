// Package attachment is the domain of what an executor is told about one
// file attached to a message it may see (IMPL-037 block C): the metadata
// carried in a run request, the delivery status ("full", "partial",
// "unsupported", "unreadable") that keeps an executor from pretending it
// examined a whole file it did not, the pure text extraction of the
// document formats the server understands and the short-lived signed token
// that lets the runner fetch one attachment's bytes without the content
// ever sitting in durable job storage. The package depends on the standard
// library and [github.com/shanja-glinka/agent-threads/services/main/internal/domain/media]
// only.
package attachment
