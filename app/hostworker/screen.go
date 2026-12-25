package hostworker

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// ComputerScreen provides the personal host's managed display and its private TailRemote address.
type ComputerScreen interface {
	ScreenAction(context.Context, string, string) (string, error)
}

// UseComputerScreen binds the signed desktop client before the personal worker starts.
func (m *WorkSessions) UseComputerScreen(c ComputerScreen) { m.screen = c }

type screenViewer struct {
	generation int64
	cancel     context.CancelFunc
	requests   chan ws1.Frame
}

func (m *WorkSessions) screenRequest(f ws1.Frame) {
	a := m.attach(f.AttachID)
	if a == nil || (!a.control && f.Action != "capture") || f.WriterGeneration != m.writer(a.key) || m.consent(m.conversationOf(a.key, "")) != "" {
		return
	}
	if a.viewer != nil && a.viewer.generation == f.WriterGeneration && len(f.Data) <= 256 {
		select {
		case a.viewer.requests <- f:
			return
		default:
		}
	}
	m.send(ws1.Frame{Type: ws1.FrameScreen, AttachID: a.id, Status: "unavailable"})
}

// Only these public diagnostics may cross the screen channel.
func screenFailure(err error) string {
	switch {
	case errors.Is(err, clisupport.ErrNoDesktopSession):
		return "no_session"
	case errors.Is(err, clisupport.ErrDesktopRuntime):
		return "incompatible_runtime"
	default:
		return ""
	}
}

// serveScreen serializes commands. Only an explicit take reserves the desktop.
// Losing the link, the terminal writer or the page cancels queued commands and releases the lease.
func (m *WorkSessions) serveScreen(ctx context.Context, a *hostAttach) {
	v := a.viewer
	defer v.cancel()
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	mode := "watch"
	active := ctx
	idle := time.NewTimer(15 * time.Second)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-idle.C:
			if release != nil {
				release()
				release = nil
				active = ctx
				mode = "watch"
			}
		case f := <-v.requests:
			if ctx.Err() != nil || m.writer(a.key) != v.generation {
				return
			}
			out := ws1.Frame{Type: ws1.FrameScreen, AttachID: a.id, Status: mode, ScreenOS: runtime.GOOS}
			switch f.Action {
			case "manual":
				if release == nil {
					held, free, err := personalupdate.OpenDesktopLease(ctx, false)
					if err != nil {
						out.Status = "busy"
					} else {
						active, release, mode = held, free, "manual"
						out.Status = mode
					}
				}
			case "watch", "agent":
				if release != nil {
					release()
					release = nil
				}
				active, mode = ctx, f.Action
				out.Status = mode
			case "capture", "remote", "click", "right", "up", "down", "key":
				if f.Action != "capture" && f.Action != "remote" && release == nil {
					out.Status = "denied"
					break
				}
				timeout := 10 * time.Second
				if f.Action == "remote" {
					timeout = 150 * time.Second
				}
				call, stop := context.WithTimeout(active, timeout)
				ticket, admitErr := m.cfg.Gate.Enter("input")
				if admitErr != nil {
					stop()
					out.Status = "unavailable"
					break
				}
				data, err := m.screen.ScreenAction(call, f.Action, f.Data)
				ticket.Leave()
				stop()
				if err != nil {
					out.Status = "failed"
					out.Reason = screenFailure(err)
				} else {
					out.Data = data
					if f.Action == "remote" {
						out.Status = "remote"
					}
				}
			default:
				out.Status = "denied"
			}
			idle.Reset(15 * time.Second)
			if ctx.Err() != nil || !m.send(out) {
				return
			}
		}
	}
}
