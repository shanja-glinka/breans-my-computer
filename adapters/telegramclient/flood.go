package telegramclient

import (
	"context"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// maxFloodRetry is the longest FLOOD_WAIT the adapter waits out before it retries once. A longer wait is returned
// to the caller, which maps it to orchestration.ErrTelegramFloodWait.
const maxFloodRetry = 5 * time.Second

// sleepContext waits for d or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// floodWaitRetry retries a call once when Telegram asks to wait at most maxFloodRetry. A longer wait, or a second
// refusal, is returned unchanged; so is a refusal of a call whose ctx forbids the repeat (orchestration.WithoutTelegramFloodRetry), and the
// first refusal when ctx ends during the wait, since Telegram refused the call and nothing was
// sent again.
func floodWaitRetry(sleep func(context.Context, time.Duration) error) telegram.Middleware {
	return telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			err := next.Invoke(ctx, in, out)
			wait, ok := tgerr.AsFloodWait(err)
			if !ok || wait > maxFloodRetry || !orchestration.TelegramFloodRetryAllowed(ctx) {
				return err
			}
			if sleep(ctx, wait) != nil || ctx.Err() != nil {
				return err
			}
			return next.Invoke(ctx, in, out)
		}
	})
}
