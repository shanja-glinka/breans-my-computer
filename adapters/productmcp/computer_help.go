package productmcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

type helpSession struct {
	address, token string
	server         *http.Server
	done           chan struct{}
	once           sync.Once
}

func (s *helpSession) Address() string { return s.address }
func (s *helpSession) Token() string   { return s.token }
func (s *helpSession) Close() error {
	var err error
	s.once.Do(func() { close(s.done); err = s.server.Close() })
	return err
}

// StartComputerHelp serves only computer_help on its own task-owned loopback listener, never product-read-v1.
func (f Factory) StartComputerHelp(ctx context.Context, call func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ports.ToolSession, error) {
	return f.StartComputerHelpAt(ctx, "", "", call)
}

// StartComputerHelpAt restores the separate private listener of a surviving main session.
func (Factory) StartComputerHelpAt(ctx context.Context, address, token string, call func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ports.ToolSession, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	bind := "127.0.0.1:0"
	if address != "" {
		u, err := url.Parse(address)
		if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/mcp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, orch.ErrInvalid
		}
		bind = u.Host
	}
	if token == "" {
		token = hex.EncodeToString(key)
	}
	if raw, err := hex.DecodeString(token); err != nil || len(raw) != 32 {
		return nil, orch.ErrInvalid
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", bind)
	if err != nil {
		return nil, err
	}
	s := &helpSession{address: "http://" + listener.Addr().String() + "/mcp", token: token, done: make(chan struct{})}
	server := mcp.NewServer(&mcp.Implementation{Name: "breans-computer-help", Version: "1"}, nil)
	server.AddReceivingMiddleware(richcheckmcp.ObserveCalls("computer_help", richcheckmcp.NewCatalog("computer_help")))
	mcp.AddTool(server, &mcp.Tool{Name: "computer_help", Description: "Сообщить кооператору компьютера владельца о препятствии. Не команда и не разрешение изменять компьютер.", InputSchema: map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"need", "diagnosis", "instruction"}, "properties": map[string]any{
			"need":      map[string]any{"type": "string", "enum": []string{"desktop_tool", "desktop_permission", "gui_session", "cli_missing", "provider_login", "other"}},
			"diagnosis": map[string]any{"type": "string", "minLength": 1, "maxLength": 600}, "instruction": map[string]any{"type": "string", "minLength": 1, "maxLength": 2000},
		},
	}}, func(ctx context.Context, _ *mcp.CallToolRequest, in personalv1.HelpCall) (*mcp.CallToolResult, any, error) {
		result := func(text string, failed bool) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
		}
		if !orch.ValidComputerHelpCall(in.Need, in.Diagnosis, in.Instruction) {
			return result("Сигнал отклонён: проверьте вид потребности и длину текста.", true)
		}
		out, err := call(ctx, in)
		if err != nil {
			return result("Сигнал не принят: текущий ход не имеет доступа к кооператору этого компьютера.", true)
		}
		words := map[string]string{"created": "Запрос передан кооператору компьютера.", "extended": "Потребность уже записана; источник добавлен к запросу.", "resolved": "Компьютер уже подтвердил готовность.", "limited": "Достигнут предел запросов или пробуждений компьютера.", "refused": "Сигнал отклонён: полномочия компьютера или хода изменились."}
		text, ok := words[out.Outcome]
		if !ok {
			text = "Сигнал не подтверждён."
		}
		return result(text, !ok || out.Outcome == "refused")
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	s.server = &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		w.Header().Set("Cache-Control", "no-store")
		handler.ServeHTTP(w, r)
	})}
	go func() { _ = s.server.Serve(listener) }()
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-s.done:
		}
	}()
	return s, nil
}
