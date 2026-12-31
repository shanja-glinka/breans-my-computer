package productmcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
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

// StartComputerHelp serves computer_help and the admitted helper page tool on its own task-owned loopback listener, never product-read-v1.
// lead is set for the turn of the lead of a Work whose owner is alone in it: only it may ask for a request to the computer's agent (D-241).
func (f Factory) StartComputerHelp(ctx context.Context, lead bool, pages *ports.HelperPages, call func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ports.ToolSession, error) {
	return startComputerHelp(ctx, "", "", lead, pages, call)
}

// helpCatalogue returns the needs a turn may name and what the tool says of itself.
func helpCatalogue(lead bool) (needs []string, description string) {
	needs = []string{"desktop_tool", "desktop_permission", "gui_session", "cli_missing", "provider_login", "other"}
	if !lead {
		return needs, helpDescription
	}
	return append(needs, personalv1.NeedTask, personalv1.NeedRole, personalv1.NeedSkill), helpDescription + helpTaskDescription + helpAuthorDescription
}

const (
	helpDescription = "Сообщить кооператору компьютера владельца о препятствии. Не команда и не разрешение изменять компьютер."
	// helpTaskDescription is added for the lead of a Work.
	helpTaskDescription = " Вид task — другое: попросить агента компьютера сделать то, чего ты и команда здесь сделать не можете (запустить, проверить, настроить на самом компьютере). " +
		"Владелец увидит карточку с точным текстом и сам решит, передать ли дело. Для task первая строка diagnosis — короткое название дела до 80 символов, дальше — зачем оно нужно; " +
		"instruction — весь текст дела: агент компьютера не видит эту Работу, поэтому назови папку, что сделать и как понять, что готово."
	// helpAuthorDescription gives the lead a way to suggest an author order without pausing Work.
	helpAuthorDescription = " Use role or skill when the team cannot handle part of the assignment or the owner asked for one. " +
		"Describe the gap in diagnosis. In instruction name the role or skill and explain what it should do. " +
		"The owner decides on a card. Continue with the current team without waiting for a decision or promising a result."
)

// helpText is the answer of the tool and whether the model should take it as a failure.
func helpText(need string, out personalv1.HelpRaiseResponse) (text string, failed bool) {
	if need == personalv1.NeedRole || need == personalv1.NeedSkill {
		switch out.Outcome {
		case personalv1.HelpTaskOffered:
			return "The card was shown to the owner. The owner will decide. Continue with the current team.", false
		case personalv1.HelpTaskText:
			return "Describe the team's gap in diagnosis and name the proposed role or skill and its purpose in instruction.", true
		default:
			return "The proposal was not confirmed. Continue with the current team.", true
		}
	}
	switch out.Outcome {
	case "created":
		return "Запрос передан кооператору компьютера.", false
	case "extended":
		return "Потребность уже записана; источник добавлен к запросу.", false
	case "resolved":
		return "Компьютер уже подтвердил готовность.", false
	case "limited":
		return "Достигнут предел запросов или пробуждений компьютера.", false
	case "refused":
		return "Сигнал отклонён: полномочия компьютера или хода изменились.", true
	case personalv1.HelpTaskOffered:
		return "Карточка показана владельцу. Дело ещё не передано. Если без ответа продолжать нельзя, закончи ход действием wait с условием " +
			work.ComputerConditionPrefix + out.RequestID + ", иначе продолжай; ответ придёт сам.", false
	case personalv1.HelpTaskLeadOnly:
		return "Дело агенту компьютера предлагает только ведущий Работы. Напиши ему, что нужно сделать на компьютере и зачем.", true
	case personalv1.HelpTaskNotHere:
		return "Дело не предложено: передать его компьютеру можно только из Работы, где кроме владельца нет людей. Скажи владельцу, что сделать самому.", true
	case personalv1.HelpTaskWaiting:
		return "Дело не предложено: владельца уже ждут несколько таких карточек. Продолжай без него или дождись ответа на них.", true
	case personalv1.HelpTaskOutdated:
		return "Дело не предложено: программа на компьютере ещё не закончила проверку или обновление. Обычно это несколько минут. Пока продолжай без этого.", true
	case personalv1.HelpTaskText:
		return "Дело не предложено: нужны короткое название в первой строке diagnosis и текст в instruction. Исправь и позови ещё раз.", true
	}
	return "Сигнал не подтверждён.", true
}

// StartComputerHelpAt restores the separate private listener of a surviving main session.
func (Factory) StartComputerHelpAt(ctx context.Context, address, token string, call func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ports.ToolSession, error) {
	return startComputerHelp(ctx, address, token, false, nil, call)
}

func startComputerHelp(ctx context.Context, address, token string, lead bool, pages *ports.HelperPages, call func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ports.ToolSession, error) {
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
	catalog := richcheckmcp.NewCatalog("computer_help")
	if pages != nil {
		catalog.Add("page_look")
		addPageLook(ctx, server, pages)
	}
	server.AddReceivingMiddleware(richcheckmcp.ObserveCalls("computer_help", catalog))
	needs, description := helpCatalogue(lead)
	// This call posts a signal or a proposed task inside Breans. Only the owner's separate
	// approval on the card can deliver that task to the computer agent.
	mcp.AddTool(server, &mcp.Tool{Name: "computer_help", Annotations: catalogAnnotations(), Description: description, InputSchema: map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"need", "diagnosis", "instruction"}, "properties": map[string]any{
			"need":      map[string]any{"type": "string", "enum": needs},
			"diagnosis": map[string]any{"type": "string", "minLength": 1, "maxLength": 600}, "instruction": map[string]any{"type": "string", "minLength": 1, "maxLength": 2000},
		},
	}}, func(ctx context.Context, _ *mcp.CallToolRequest, in personalv1.HelpCall) (*mcp.CallToolResult, any, error) {
		result := func(text string, failed bool) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
		}
		if !slices.Contains(needs, in.Need) || !orch.ValidComputerHelpCall(in.Need, in.Diagnosis, in.Instruction) {
			return result("Сигнал отклонён: проверьте вид потребности и длину текста.", true)
		}
		out, err := call(ctx, in)
		if err != nil {
			return result("Сигнал не принят: текущий ход не имеет доступа к кооператору этого компьютера.", true)
		}
		return result(helpText(in.Need, out))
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
