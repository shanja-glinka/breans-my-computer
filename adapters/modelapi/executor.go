// Package modelapi runs isolated Gemini and DeepSeek API turns through the host's executor port.
package modelapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	maxRequestBytes  = 32 << 20
	maxResponseBytes = 16 << 20
	maxToolRounds    = 16
	maxToolCalls     = 64
	maxTokens        = 32768
)

var (
	errProvider    = errors.New("model API request failed")
	errResponse    = errors.New("model API returned no usable answer")
	errBounds      = errors.New("model API turn exceeds its bounds")
	errTools       = errors.New("model API tool catalog is unavailable")
	errCredentials = errors.New("model API credentials are unavailable")
)

// Config binds one executor to a provider and, optionally, one exact principal's key.
type Config struct {
	Provider  string
	APIKey    string
	Principal string
	// Transport optionally supplies a trusted HTTP RoundTripper for provider requests.
	// Requests still target the fixed provider origin. Local MCP uses a separate transport.
	Transport http.RoundTripper
}

// Executor translates a host turn into an API request and mediates its attempt-owned tools.
type Executor struct {
	cfg Config
}

var (
	_ ports.CLIExecutor  = (*Executor)(nil)
	_ ports.LoginChecker = (*Executor)(nil)
)

// New creates a concurrent-safe SDK executor.
func New(cfg Config) *Executor { return &Executor{cfg: cfg} }

// LoginState reports local configuration availability without testing the key.
func (e *Executor) LoginState(_ context.Context) string {
	if e.cfg.Principal != "" && strings.TrimSpace(e.cfg.APIKey) != "" {
		return ports.LoginPresent
	}
	return ports.LoginMissing
}

// Probe describes the installed adapter without sending any provider request.
func (e *Executor) Probe(ctx context.Context) (ports.Capabilities, error) {
	var version string
	switch e.cfg.Provider {
	case "gemini":
		version = clisupport.GeminiSDK
	case "deepseek":
		version = clisupport.DeepSeekSDK
	default:
		return ports.Capabilities{}, errors.New("unknown model API provider")
	}
	features := []string{"start", "cancel", "model", "effort", "output_schema", "usage", "tools:none", "tools:product-read-v1", "mcp:per-job"}
	if e.cfg.Provider == "gemini" {
		features = append(features, ports.NativeImageFeature)
	}
	return ports.Capabilities{
		Executor: e.cfg.Provider, CLIVersion: version, VerifiedVersion: version,
		BinaryDigest: e.cfg.Provider + "-sdk-" + version,
		Features:     features,
		Login:        e.LoginState(ctx),
	}, nil
}

func (e *Executor) key(turn ports.Turn) string {
	if turn.ProviderAPIKey != "" {
		return strings.TrimSpace(turn.ProviderAPIKey)
	}
	if !turn.CrossPerson && e.cfg.Principal != "" && turn.Principal == e.cfg.Principal {
		return strings.TrimSpace(e.cfg.APIKey)
	}
	return ""
}

// SupportsPublicSearch reports whether the turn can combine its selected model and tool policy with hosted public search.
func (e *Executor) SupportsPublicSearch(turn ports.Turn) bool {
	model, ok := e.model(turn.Model)
	// The hosted search protocol accepts text output and no client tools.
	if !ok || model != "deepseek-flash" || len(turn.OutputSchema) != 0 || turn.ImagePrompt != "" ||
		turn.ComputerUseCommand != "" || len(turn.Attachments) != 0 || len(turn.Prepared) != 0 {
		return false
	}
	endpoints, err := toolEndpoints(turn, false)
	return err == nil && len(endpoints) == 0
}

func (e *Executor) model(model string) (string, bool) {
	if e.cfg.Provider != "gemini" && e.cfg.Provider != "deepseek" {
		return "", false
	}
	if model == "" {
		model = models.Role(models.ExecutorDefault, e.cfg.Provider).ID
	}
	entry, ok := models.Current(model)
	return model, ok && entry.Executor == e.cfg.Provider
}

type requestState struct {
	started      bool
	allowSilence bool
	failure      error
	lifecycle    *ports.TurnLifecycle
	first        sync.Once
}

func (s *requestState) safeFailure() error {
	if s.failure != nil {
		return s.failure
	}
	return errProvider
}

func (s *requestState) output() {
	s.first.Do(func() {
		if s.lifecycle != nil && s.lifecycle.FirstOutput != nil {
			s.lifecycle.FirstOutput()
		}
	})
}

// Run runs one bounded turn using only the attempt's declared credentials and tools.
func (e *Executor) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if turn.ImagePrompt != "" {
		return e.GenerateNativeImage(ctx, turn, turn.ImagePrompt)
	}
	start := time.Now()
	key := e.key(turn)
	if key == "" {
		return ports.TurnResult{}, notStarted(errCredentials)
	}
	model, ok := e.model(turn.Model)
	if !ok {
		return ports.TurnResult{}, notStarted(errors.New("unsupported model API model"))
	}
	if turn.NativeHandle != "" || turn.Mode == ports.TurnResume || turn.ComputerUseCommand != "" {
		return ports.TurnResult{}, notStarted(errors.New("model API turn requires a reconstructed prompt and its supported tool catalog"))
	}
	ctx, cancel := context.WithTimeout(ctx, turnTimeout(turn))
	defer cancel()
	if err := ctx.Err(); err != nil {
		return ports.TurnResult{}, notStarted(err)
	}
	vision := e.cfg.Provider == "gemini" || model == "deepseek-flash"
	input, err := preparedInput(turn, vision)
	if err != nil {
		return ports.TurnResult{}, notStarted(err)
	}
	schema, validator, err := outputSchema(turn.OutputSchema)
	if err != nil {
		return ports.TurnResult{}, notStarted(err)
	}
	tools, err := openTools(ctx, turn, vision)
	if err != nil {
		return ports.TurnResult{}, notStarted(err)
	}
	defer tools.close()

	state := &requestState{lifecycle: turn.Lifecycle}
	result := ports.TurnResult{Model: model, Output: json.RawMessage("null")}
	usage := usageAccumulator{value: orch.Usage{Scope: orch.UsageTurnDelta, Model: model, Complete: true}}
	switch e.cfg.Provider {
	case "gemini":
		err = e.runGemini(ctx, key, model, turn, input, schema, tools, state, &result, &usage)
	case "deepseek":
		if turn.Tools == producttools.FactsPolicy {
			tool := e.publicSearchTool(key, &usage, 4, events)
			if _, exists := tools.defs[tool.name]; exists {
				return ports.TurnResult{}, notStarted(errTools)
			}
			tools.defs[tool.name] = tool
		}
		err = e.runDeepSeek(ctx, key, model, turn, input, tools, state, &result, &usage)
	}
	result.DurationMS = time.Since(start).Milliseconds()
	if usage.seen {
		usage.value.Complete = usage.value.Complete && err == nil
		result.Usage = &usage.value
	}
	if err != nil {
		result.RawText = ""
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if !state.started {
			err = notStarted(err)
		}
		return result, err
	}
	raw := strings.TrimSpace(result.RawText)
	var decoded any
	if json.Unmarshal([]byte(raw), &decoded) == nil {
		if validator != nil && validator.Validate(decoded) != nil {
			result.RawText = ""
			return result, errResponse
		}
		result.Output = json.RawMessage(raw)
	} else if validator != nil {
		result.RawText = ""
		return result, errResponse
	}
	return result, nil
}

func outputSchema(raw json.RawMessage) (map[string]any, *jsonschema.Resolved, error) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	errSchema := errors.New("invalid model API output schema")
	var schema map[string]any
	var parsed jsonschema.Schema
	if len(raw) > 256<<10 || json.Unmarshal(raw, &schema) != nil || len(schema) == 0 || json.Unmarshal(raw, &parsed) != nil {
		return nil, nil, errSchema
	}
	resolved, err := parsed.Resolve(nil)
	if err != nil {
		return nil, nil, errSchema
	}
	return schema, resolved, nil
}

func turnTimeout(turn ports.Turn) time.Duration {
	if turn.Timeout > 0 {
		return turn.Timeout
	}
	return 5 * time.Minute
}

func notStarted(err error) error { return fmt.Errorf("%w: %w", ports.ErrNotStarted, err) }

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func (e *Executor) client(host, path string, state *requestState, limit int) *http.Client {
	transport := e.cfg.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &http.Client{
		CheckRedirect: refuseRedirect,
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != host ||
				req.URL.Path != path || req.URL.User != nil || req.URL.RawQuery != "" {
				return nil, errProvider
			}
			if req.ContentLength > maxRequestBytes {
				return nil, errBounds
			}
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			if !state.started {
				state.started = true
				if state.lifecycle != nil && state.lifecycle.Started != nil {
					state.lifecycle.Started()
				}
			}
			state.failure = nil
			resp, err := transport.RoundTrip(req)
			if err != nil {
				state.failure = &ports.ProviderFailure{Kind: ports.ErrorKindProviderNetwork, Err: errProvider}
				return nil, errProvider
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				state.failure = providerHTTPFailure(resp)
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
				return nil, errProvider
			}
			return boundedResponse(resp, nil, limit)
		}),
	}
}

func providerHTTPFailure(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &ports.ProviderFailure{Kind: ports.ErrorKindAuthLost, Err: errProvider}
	case http.StatusPaymentRequired:
		return &ports.ProviderFailure{Kind: ports.ErrorKindBilling, Err: errProvider}
	case http.StatusTooManyRequests:
		reason := &ports.ProviderFailure{Kind: ports.ErrorKindRateLimit, Err: errProvider}
		return &ports.ProviderLimitError{ResetAt: retryAfter(resp.Header.Get("Retry-After")), Err: reason}
	default:
		return errProvider
	}
}

func retryAfter(value string) time.Time {
	now := time.Now()
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil && seconds <= 86400 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	reset, err := http.ParseTime(value)
	if err != nil || !reset.After(now) || reset.After(now.Add(24*time.Hour)) {
		return time.Time{}
	}
	return reset
}

func refuseRedirect(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

func boundedResponse(resp *http.Response, err error, limit int) (*http.Response, error) {
	if err != nil {
		return nil, err
	}
	if resp.Body != nil {
		resp.Body = &boundedBody{ReadCloser: resp.Body, left: limit}
	}
	return resp, nil
}

type boundedBody struct {
	io.ReadCloser
	left int
}

func (b *boundedBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf[:min(len(buf), b.left+1)])
	b.left -= n
	if b.left < 0 {
		b.left = 0
		return 0, errBounds
	}
	return n, err
}

type usageAccumulator struct {
	value            orch.Usage
	seen             bool
	unreportedOutput int64
}

func (u *usageAccumulator) remainingOutput() int64 {
	return max(0, maxTokens-u.value.OutputTokens-u.unreportedOutput)
}

func (u *usageAccumulator) add(input, cached, output int64, complete bool) {
	u.value.Complete = u.value.Complete && complete
	if !complete {
		return
	}
	u.seen = true
	fresh := input - cached
	u.value.InputTokens += fresh
	u.value.CachedTokens += cached
	u.value.OutputTokens += output
	u.value.PeakRequestInputTokens = max(u.value.PeakRequestInputTokens, input)
	u.value.ContextTokens, u.value.ContextOutputTokens = input, output
}

func value[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// ReportsWebSearch marks an executor that reports its search calls without their arguments.
func (*Executor) ReportsWebSearch() {}
