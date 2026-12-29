package hostworker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/providerwire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

type toolReads struct {
	voices         voiceJobs
	turn           context.Context
	speech         *Speech
	mu             sync.Mutex
	closed         bool
	workKey        string
	worker         *Worker
	attempt        *attempt
	env            ports.Envelope
	workdir        string
	resourceRoot   *os.Root
	resourcePrefix string
	nativeAllowed  bool
	remaining      int64
	calls          int
	cache          map[string]cachedToolResult
	invoke         func(context.Context, producttools.Call) (producttools.Result, error)
	trace          func(context.Context, toolTrace) error
}

type cachedToolResult struct {
	result        producttools.Result
	contentDigest string
	contentSize   int64
}

type toolTrace = producttools.Trace

func (s *toolReads) sendTrace(ctx context.Context, t toolTrace) error {
	if s.trace != nil {
		return s.trace(ctx, t)
	}
	return s.attempt.send(ctx, orch.ReceiptProgress, t)
}

func (s *toolReads) read(ctx context.Context, c producttools.Call) (producttools.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return producttools.Result{}, producttools.ErrDenied
	}
	out, err := s.readOnce(ctx, c)
	if err != nil {
		traced := c
		traced.Memory = nil
		_ = s.sendTrace(ctx, toolTrace{Type: "product_tool_result", Call: traced, Status: "failed"})
	}
	return out, err
}

func (s *toolReads) readOnce(ctx context.Context, c producttools.Call) (producttools.Result, error) {
	c.RemainingBytes = s.remaining
	if err := c.Validate(); err != nil {
		return producttools.Result{}, err
	}
	if c.Representation == "original" && !s.nativeAllowed {
		return producttools.Result{}, producttools.ErrUnsupported
	}
	if s.calls >= producttools.MaxCalls || s.remaining <= 0 {
		return producttools.Result{}, producttools.ErrBudget
	}
	s.calls++
	// The journal names a memory write by its kind and call, never by the text the model proposed (D-157).
	traced := c
	traced.Memory = nil
	if err := s.sendTrace(ctx, toolTrace{Type: "product_tool_call", Call: traced, Status: "requested"}); err != nil {
		return producttools.Result{}, err
	}
	invoke := s.invoke
	if invoke == nil {
		link, ok := s.worker.link.(ports.ToolLink)
		if !ok {
			return producttools.Result{}, producttools.ErrDenied
		}
		invoke = func(ctx context.Context, call producttools.Call) (producttools.Result, error) {
			return link.ProductTool(ctx, s.env.AttemptID, s.env.Fence, call)
		}
	}
	keyCall := c
	keyCall.CallID = ""
	keyCall.Recheck = false
	keyCall.RemainingBytes = 0
	keyBytes, _ := json.Marshal(keyCall)
	key := contextstate.Digest(keyBytes)
	entry, cached := s.cache[key]
	// Memory writes and current portfolio reads always go to the origin. A portfolio page is never replayed after its audience or facts change.
	uncacheable := c.Operation == producttools.OpTranscribeAudio || c.Operation == producttools.OpRecordMemory || c.Operation == producttools.OpWorkPortfolio
	cached = cached && !uncacheable
	out := entry.result
	var err error
	switch {
	case c.Operation == producttools.OpTranscribeAudio:
		key := voiceSource{c.MessageID, c.MediaID, c.Revision}
		result, e := s.voices.transcribe(ctx, s.turn, s.speech, key, func(ctx context.Context, recheck bool) (toolv1.Result, error) {
			call := c
			call.Recheck = recheck
			res, err := invoke(ctx, call)
			return providerwire.ToolResult(res), err
		})
		out, err = providerwire.ToolResultFrom(result), e
	case cached && c.Operation != "list_resources":
		// A reused result is not an authority. The source owner rechecks current
		// access, scope and exact version before the cached bytes are disclosed.
		check := c
		check.Recheck = true
		_, err = invoke(ctx, check)
		if err == nil && c.Representation == "original" && !s.originalIntact(ctx, c, entry) {
			// Origin metadata is not proof of local file bytes. Re-admit and
			// replace a missing or changed copy with the authorized original.
			cached = false
			out, err = invoke(ctx, c)
		}
	default:
		out, err = invoke(ctx, c)
	}
	if err != nil {
		return producttools.Result{}, err
	}
	visible := out
	if c.Representation == "original" {
		visible.Data = nil
		visible.LocalPath = filepath.Join(s.workdir, ".resources", fmt.Sprintf("%s-%d", c.MediaID, c.Revision))
	}
	raw, err := json.Marshal(visible)
	if err != nil {
		return producttools.Result{}, err
	}
	cost := int64(len(raw))
	if cost > s.remaining {
		return producttools.Result{}, producttools.ErrBudget
	}
	s.remaining -= cost
	contentDigest := entry.contentDigest
	contentSize := entry.contentSize
	if !cached {
		contentDigest = ""
		contentSize = int64(len(out.Data))
	}
	// A bounded WAV prefix is a usable local file, even when it is marked partial.
	materialize := c.Representation == "original" && !cached && (out.Status == "full" || out.Status == "partial" && out.Voice != nil && len(out.Data) != 0)
	if len(out.Data) > 0 || materialize {
		contentDigest = contextstate.Digest(out.Data)
	}
	if materialize {
		if uuid.Validate(c.MediaID) != nil {
			return producttools.Result{}, producttools.ErrInvalid
		}
		root, closeRoot, err := s.openResourceRoot()
		if err != nil {
			return producttools.Result{}, err
		}
		defer closeRoot()
		if err := root.MkdirAll(filepath.Join(s.resourcePrefix, ".resources"), 0o750); err != nil && !os.IsExist(err) {
			return producttools.Result{}, err
		}
		path := filepath.Join(s.resourcePrefix, ".resources", fmt.Sprintf("%s-%d", c.MediaID, c.Revision))
		// Replace a cache copy without following a model-planted symlink.
		if err := root.Remove(path); err != nil && !os.IsNotExist(err) {
			return producttools.Result{}, err
		}
		f, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
		if err != nil {
			return producttools.Result{}, err
		}
		_, writeErr := f.Write(out.Data)
		closeErr := f.Close()
		if writeErr != nil {
			return producttools.Result{}, writeErr
		}
		if closeErr != nil {
			return producttools.Result{}, closeErr
		}
		out.Data = nil
		out.LocalPath = filepath.Join(s.workdir, ".resources", fmt.Sprintf("%s-%d", c.MediaID, c.Revision))
	}
	if err := s.sendTrace(ctx, toolTrace{Type: "product_tool_result", Call: traced, ResultDigest: contextstate.Digest(raw), ContentDigest: contentDigest, Bytes: cost, Cached: cached, Status: out.Status}); err != nil {
		return producttools.Result{}, err
	}
	if !cached && !uncacheable {
		s.cache[key] = cachedToolResult{result: out, contentDigest: contentDigest, contentSize: contentSize}
	}
	return out, nil
}

// originalIntact checks the actual regular file without following a leaf symlink.
// Reading the local cache consumes no new provider bytes and never opens auth paths.
func (s *toolReads) originalIntact(ctx context.Context, c producttools.Call, entry cachedToolResult) bool {
	if uuid.Validate(c.MediaID) != nil || entry.contentDigest == "" || entry.contentSize < 0 || entry.contentSize > producttools.MaxResultBytes || ctx.Err() != nil {
		return false
	}
	root, closeRoot, err := s.openResourceRoot()
	if err != nil {
		return false
	}
	defer closeRoot()
	path := filepath.Join(s.resourcePrefix, ".resources", fmt.Sprintf("%s-%d", c.MediaID, c.Revision))
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close() //nolint:errcheck // read-only cache file
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != entry.contentSize {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, entry.contentSize+1))
	return err == nil && ctx.Err() == nil && int64(len(data)) == entry.contentSize && contextstate.Digest(data) == entry.contentDigest
}

func (s *toolReads) openResourceRoot() (*os.Root, func(), error) {
	if s.resourceRoot != nil {
		return s.resourceRoot, func() {}, nil
	}
	r, e := os.OpenRoot(s.workdir)
	return r, func() {
		if r != nil {
			_ = r.Close()
		}
	}, e
}
