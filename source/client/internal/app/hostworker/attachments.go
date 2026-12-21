package hostworker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// maxAttachmentBytes bounds one fetched attachment on the host.
const maxAttachmentBytes = 16 << 20

// imageExtension maps the image types a CLI accepts to file extensions.
func imageExtension(mime string) (string, bool) {
	ext, ok := map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif", "image/webp": "webp"}[mime]
	return ext, ok
}

// describeAttachment is the Russian, agent-facing status line of one
// attachment: the file, its message and honestly how much of it arrived
// (block C of IMPL-037: an agent never acts as if it studied a file it did
// not get). Wording is the one the removed runner used.
func describeAttachment(a ports.Attachment) string {
	label := fmt.Sprintf("Файл «%s» (сообщение %s)", a.Name, a.MessageID)
	switch a.Status {
	case "full":
		if a.Kind == "image" {
			return label + ": изображение передано полностью."
		}
		return label + ": текст документа передан полностью."
	case "partial":
		return fmt.Sprintf("%s: содержимое передано частично — %s.", label, orDefault(a.Reason, "часть содержимого"))
	case "not_read":
		return label + ": доступны только метаданные; содержимое ещё не читалось. Используй read_attachment при необходимости."
	case "unsupported":
		return fmt.Sprintf("%s: содержимое не передано — %s.", label, orDefault(a.Reason, "формат не поддерживается"))
	case "unreadable":
		if a.Reason != "" {
			return fmt.Sprintf("%s: содержимое не передано — файл не удалось прочитать: %s.", label, a.Reason)
		}
		return label + ": содержимое не передано — файл не удалось прочитать."
	default:
		return label + ": статус доставки неизвестен."
	}
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// prepareAttachments fetches what Core promised (full or partial content)
// and stages it for the CLI. A failed fetch never fails the turn: that one
// attachment becomes unreadable with a reason, so one bad file cannot take
// down the run. Images are written under dir, which the caller removes
// after the turn. The remaining permit byte budget prioritizes newest content
// and marks excluded files explicitly rather than refusing the text turn.
func (w *Worker) prepareAttachments(ctx context.Context, attachments []ports.Attachment, dir string, budget int64) []ports.PreparedAttachment {
	out := make([]ports.PreparedAttachment, 0, len(attachments))
	var size int64
	for _, a := range attachments {
		if a.FetchURL != "" && (a.Status == "full" || a.Status == "partial") {
			// Descriptors were admitted before the host fetched content. Keep
			// an honest status even when the remaining byte budget cannot carry
			// that content; one old image must not cancel the entire turn.
			a.Status, a.Reason = "unsupported", attachment.RunLimitReason("объём входных данных")
		}
		p := ports.PreparedAttachment{Name: a.Name, Note: describeAttachment(a)}
		out = append(out, p)
		size += preparedInputBytes(p)
	}
	// Core supplies oldest-first descriptors. Preserve the existing delivery
	// priority: newest files first, while retaining every file's status line.
	for i := len(attachments) - 1; i >= 0; i-- {
		p := w.prepareOne(ctx, attachments[i], dir)
		available := budget - size + preparedInputBytes(out[i])
		if cost := preparedInputBytes(p); cost <= available {
			out[i], size = p, size-preparedInputBytes(out[i])+cost
		} else if p.ImagePath != "" {
			_ = os.Remove(p.ImagePath)
		}
	}
	return out
}

func (w *Worker) prepareOne(ctx context.Context, a ports.Attachment, dir string) ports.PreparedAttachment {
	p := ports.PreparedAttachment{Name: a.Name}
	unreadable := func(reason string) ports.PreparedAttachment {
		a.Status, a.Reason = "unreadable", reason
		p.Note = describeAttachment(a)
		return p
	}
	if a.FetchURL == "" || (a.Status != "full" && a.Status != "partial") || w.cfg.Fetcher == nil {
		if w.cfg.Fetcher == nil && a.FetchURL != "" && (a.Status == "full" || a.Status == "partial") {
			return unreadable("хост не может получить содержимое")
		}
		p.Note = describeAttachment(a)
		return p
	}
	body, err := w.cfg.Fetcher.Fetch(ctx, a.FetchURL, maxAttachmentBytes)
	if err != nil {
		return unreadable("не удалось получить содержимое")
	}
	if a.Kind != "image" {
		p.DocumentText, p.Note = string(body), describeAttachment(a)
		return p
	}
	ext, ok := imageExtension(a.MIME)
	if !ok {
		return unreadable("неожиданный формат изображения")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return unreadable("не удалось сохранить изображение")
	}
	path := filepath.Join(dir, filepath.Base(a.MediaID)+"."+ext)
	if err := writeTurnFile(path, body); err != nil {
		return unreadable("не удалось сохранить изображение")
	}
	p.ImagePath, p.ImageMIME, p.Note = path, a.MIME, describeAttachment(a)
	return p
}

// writeTurnFile replaces path with data without following a planted final
// symlink: the isolated CLI user shares the session tree (cmd/hostworker).
func writeTurnFile(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // path is built inside the turn workdir
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
