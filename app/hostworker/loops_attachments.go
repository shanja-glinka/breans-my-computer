package hostworker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "golang.org/x/image/webp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

const (
	loopAttachmentDirPrefix = ".loop-input-"
	// Match Core's default MEDIA_MAX_PIXELS before allocating the decoded raster.
	loopAttachmentMaxPixels = 30_000_000
	loopAudioBytes          = 5_760_044
	// LoopAudioTimeout also bounds the underlying HTTP request for the WAV prefix.
	LoopAudioTimeout = 30 * time.Second
)

func (l *AssistantLoops) prepareLoopAttachments(ctx context.Context, key string, files []loopv1.Attachment, budget int64) (images []string, audio, text, dir string) {
	// Core selects one recording. Stage it outside the document deadline and byte budget.
	var prefix string
	ordinary := make([]loopv1.Attachment, 0, len(files))
	for i, f := range files {
		if f.Kind != "audio" {
			ordinary = append(ordinary, f)
			continue
		}
		if audio != "" || (f.Status != "full" && f.Status != "partial") {
			continue
		}
		a := ports.Attachment{Name: f.Name, Kind: f.Kind, MIME: f.MIME, Status: f.Status, Reason: f.Reason, FetchURL: f.FetchURL}
		call, cancel := context.WithTimeout(ctx, LoopAudioTimeout)
		var reason string
		audio, _, reason = l.prepareLoopFile(call, key, len(files)+i, a, 0, &dir)
		cancel()
		if reason != "" {
			f.FetchURL, f.Status, f.Reason = "", "unreadable", reason
			ordinary = append(ordinary, f)
			continue
		}
		// The message itself says that there is no text yet: without this line a model that hears would still ask for one.
		prefix = "Звук голосового сообщения приложен. Слушай его сам, transcribe_audio нужен, только если не расслышал."
		if f.Status == "partial" {
			prefix += " Передано только начало записи. Уточни остальное у автора."
		}
	}
	images, text = l.prepareOrdinary(ctx, key, ordinary, budget, &dir)
	if prefix != "" && int64(len(text)+len(prefix)+4) <= budget {
		text = joinInput(prefix, text)
	}
	return images, audio, text, dir
}

func (l *AssistantLoops) prepareOrdinary(ctx context.Context, key string, files []loopv1.Attachment, budget int64, dir *string) (images []string, text string) {
	if len(files) == 0 {
		return nil, ""
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	attachments := make([]ports.Attachment, len(files))
	prepared := make([]ports.PreparedAttachment, len(files))
	// Reserve the status lines first as Chat does, plus their separators in the loop input.
	size := int64(2 * len(files))
	for i, file := range files {
		a := ports.Attachment{MediaID: file.MediaID, MessageID: file.MessageID, Name: file.Name, MIME: file.MIME, Kind: file.Kind, Status: file.Status, Reason: file.Reason, FetchURL: file.FetchURL}
		attachments[i] = a
		if a.Status == "full" || a.Status == "partial" {
			if a.FetchURL == "" {
				a.Status, a.Reason = "unreadable", "хост не может получить содержимое"
			} else {
				a.Status, a.Reason = "unsupported", attachment.RunLimitReason("объём входных данных")
			}
		}
		prepared[i] = ports.PreparedAttachment{Name: a.Name, Note: describeAttachment(a)}
		size += preparedInputBytes(prepared[i])
	}
	// Core orders descriptors oldest first. Spend the remaining bytes from the newest file back.
	for i := len(attachments) - 1; i >= 0; i-- {
		a := attachments[i]
		statusCost := preparedInputBytes(prepared[i])
		available := budget - size + statusCost
		if available <= 0 || a.FetchURL == "" || (a.Status != "full" && a.Status != "partial") {
			continue
		}
		videoBytes := int64(0)
		if attachment.IsVideo(a.MIME) {
			// Reserve the status/name framing and leave only the share that
			// fits in base64. Even a failed fetch retains the status line.
			videoBytes = min(max(0, available-512)/4*3, attachment.MaxVideoPreviewBytes)
			if videoBytes < 512 {
				continue
			}
		}
		path, document, reason := l.prepareLoopFile(call, key, i, a, videoBytes, dir)
		if reason != "" {
			a.Status, a.Reason = "unreadable", reason
		}
		p := ports.PreparedAttachment{Name: a.Name, Note: describeAttachment(a), DocumentText: document, ImagePath: path}
		cost := preparedInputBytes(p)
		if document != "" {
			cost += int64(len("\n\n### \n"))
		}
		if cost <= available {
			prepared[i] = p
			size += cost - statusCost
		} else if path != "" {
			_ = os.Remove(path) // The enclosing staging directory is still tracked for cleanup.
		}
	}
	if budget > 0 && size > budget {
		// Even the status lines do not fit the signed bound (review round 4, F1B-23): one line names how many files were left out.
		for _, p := range prepared {
			if p.ImagePath != "" {
				_ = os.Remove(p.ImagePath)
			}
		}
		line := fmt.Sprintf("Вложений не передано: %d — не помещаются в объём входа.", len(files))
		if int64(len(line))+2 > budget {
			// Not even this line fits: nothing about the files is added (the bound is signed; the input text itself is Messenger's).
			return nil, ""
		}
		return nil, line
	}
	var content strings.Builder
	for _, p := range prepared {
		if p.ImagePath != "" {
			images = append(images, p.ImagePath)
		}
		content.WriteString(p.Note)
		if p.DocumentText != "" {
			fmt.Fprintf(&content, "\n\n### %s\n%s", p.Name, p.DocumentText)
		}
		content.WriteString("\n\n")
	}
	return images, strings.TrimSpace(content.String())
}

func (l *AssistantLoops) prepareLoopFile(ctx context.Context, key string, index int, a ports.Attachment, videoBytes int64, dir *string) (path, document, reason string) {
	if a.Status != "full" && a.Status != "partial" {
		return "", "", ""
	}
	if a.FetchURL == "" || l.cfg.Fetcher == nil {
		return "", "", "хост не может получить содержимое"
	}
	limit := int64(maxAttachmentBytes)
	var ext, imageMIME string
	switch a.Kind {
	case "audio":
		if a.MIME != "audio/wav" {
			return "", "", "неожиданный формат звука"
		}
		ext, limit = "wav", loopAudioBytes
	case "image":
		var ok bool
		ext, ok = imageExtension(a.MIME)
		if !ok || a.Status != "full" {
			return "", "", "неожиданный формат изображения"
		}
		limit = attachment.MaxImageBytes
		imageMIME = a.MIME
	case "document":
		if attachment.IsVideo(a.MIME) {
			ext, imageMIME, limit = "jpg", "image/jpeg", videoBytes
		}
	default:
		return "", "", "неожиданный вид файла"
	}
	body, err := l.cfg.Fetcher.Fetch(ctx, a.FetchURL, limit)
	if err != nil || len(body) == 0 || int64(len(body)) > limit {
		return "", "", "не удалось получить содержимое"
	}
	if ext == "" {
		if !utf8.Valid(body) {
			return "", "", "не удалось прочитать текст документа"
		}
		return "", string(body), ""
	}
	if a.Kind == "audio" && (len(body) < 44 || string(body[:4]) != "RIFF" || string(body[8:12]) != "WAVE") {
		return "", "", "не удалось прочитать запись"
	}
	if imageMIME != "" && !decodesLoopImage(body, imageMIME) {
		return "", "", "не удалось декодировать изображение"
	}
	thread := l.workDir(key)
	if *dir == "" {
		*dir, err = os.MkdirTemp(thread, loopAttachmentDirPrefix)
		if err != nil {
			return "", "", "не удалось сохранить вложение"
		}
		// A system host shares the thread directory with the agent group before the unit reads what the host stages in it (IMPL-083 F01).
		if err := l.shareStaged(thread); err != nil {
			return "", "", "не удалось сохранить вложение"
		}
	}
	path = filepath.Join(*dir, fmt.Sprintf("%d.%s", index, ext))
	if err := writeTurnFile(path, body); err != nil {
		return "", "", "не удалось сохранить вложение"
	}
	// writeTurnFile creates the file with mode 0600, so the share runs once more after the file exists (IMPL-083 F01).
	if err := l.shareStaged(thread); err != nil {
		return "", "", "не удалось сохранить вложение"
	}
	return path, "", ""
}

func decodesLoopImage(body []byte, mime string) bool {
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || mime != "image/"+format || config.Width < 1 || config.Height < 1 ||
		config.Width > loopAttachmentMaxPixels/config.Height {
		return false
	}
	if format == "gif" {
		if !loopGIFFramesFit(body) {
			return false
		}
		_, err = gif.DecodeAll(bytes.NewReader(body))
	} else {
		_, _, err = image.Decode(bytes.NewReader(body))
	}
	return err == nil
}

// gif.DecodeAll retains every decoded frame, so check the frame sizes before decoding.
func loopGIFFramesFit(data []byte) bool {
	if len(data) < 13 {
		return false
	}
	start := 13 + gifColorTableBytes(data[10])
	if start >= len(data) {
		return false
	}
	data = data[start:]
	pixels := loopAttachmentMaxPixels
	for len(data) != 0 {
		switch data[0] {
		case 0x3b: // Trailer.
			return true
		case 0x21: // Extension introducer and label.
			if len(data) < 2 {
				return false
			}
			data = data[2:]
		case 0x2c: // Image descriptor, optional palette, and LZW code size.
			if len(data) < 11 {
				return false
			}
			width := int(binary.LittleEndian.Uint16(data[5:7]))
			height := int(binary.LittleEndian.Uint16(data[7:9]))
			if width == 0 || height == 0 || width > pixels/height {
				return false
			}
			pixels -= width * height
			start = 11 + gifColorTableBytes(data[9])
			if start >= len(data) {
				return false
			}
			data = data[start:]
		default:
			return false
		}
		// Extensions and image data are both sequences of length-prefixed sub-blocks.
		for len(data) != 0 && data[0] != 0 {
			size := int(data[0]) + 1
			if size >= len(data) {
				return false
			}
			data = data[size:]
		}
		if len(data) == 0 {
			return false
		}
		data = data[1:]
	}
	return false
}

func gifColorTableBytes(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 3 * (2 << (flags & 7))
}

func (l *AssistantLoops) clearLoopAttachments(s *loopSession) {
	s.voices.stop()
	for _, dir := range s.attachmentDirs {
		l.removeLoopAttachmentDir(dir)
	}
	s.attachmentDirs = nil
}

func (l *AssistantLoops) clearRestartedLoopAttachments() {
	if l.cfg.WorkDir != nil {
		l.clearRestartedSystemAttachments()
		return
	}
	sessions, err := os.ReadDir(l.workRoot())
	if err != nil {
		return
	}
	for _, entry := range sessions {
		if entry.IsDir() && loopv1.ValidSessionKey(entry.Name()) {
			l.clearStagedLoopAttachmentDirs(l.workDir(entry.Name()))
		}
	}
}

// clearRestartedSystemAttachments sweeps the staged directories of the threads of a system host at start. Their thread directories lie
// under each principal's server tree, and the sweep learns the principal of each from the session records of the loop state, since the
// sessions are not loaded yet. A record that loadState would drop is skipped (IMPL-083 F01).
func (l *AssistantLoops) clearRestartedSystemAttachments() {
	dir := l.stateDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		key, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !loopv1.ValidSessionKey(key) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // The validated session key is a single path component.
		if err != nil {
			continue
		}
		var st loopState
		if json.Unmarshal(raw, &st) != nil || st.Key != key {
			continue
		}
		l.clearStagedLoopAttachmentDirs(l.threadDir(st.Principal, key))
	}
}

// shareStaged makes the thread directory readable to the agent group through the host's PrepareWorkDir hook. A personal computer has no
// hook, and its staged files keep their modes (IMPL-083 F01).
func (l *AssistantLoops) shareStaged(thread string) error {
	if l.cfg.PrepareWorkDir == nil {
		return nil
	}
	return l.cfg.PrepareWorkDir(thread)
}

func (l *AssistantLoops) clearStagedLoopAttachmentDirs(cwd string) {
	entries, err := os.ReadDir(cwd)
	if err != nil {
		return
	}
	for _, entry := range entries {
		suffix, match := strings.CutPrefix(entry.Name(), loopAttachmentDirPrefix)
		if _, err := strconv.ParseUint(suffix, 10, 32); match && entry.IsDir() && err == nil {
			l.removeLoopAttachmentDir(filepath.Join(cwd, entry.Name()))
		}
	}
}

func (l *AssistantLoops) removeLoopAttachmentDir(dir string) {
	if dir == "" {
		return
	}
	if err := l.removeStagedDir(dir); err != nil {
		l.mu.Lock()
		l.attachmentRemovals[dir] = struct{}{}
		l.mu.Unlock()
		l.cfg.Log.WarnContext(l.ctx, "loop attachment cleanup failed")
	}
}

func (l *AssistantLoops) retryLoopAttachmentRemovals() {
	l.mu.Lock()
	dirs := make([]string, 0, len(l.attachmentRemovals))
	for dir := range l.attachmentRemovals {
		dirs = append(dirs, dir)
	}
	l.mu.Unlock()
	for _, dir := range dirs {
		if err := l.removeStagedDir(dir); err == nil {
			l.mu.Lock()
			delete(l.attachmentRemovals, dir)
			l.mu.Unlock()
		}
	}
}

func (l *AssistantLoops) runLoopAttachmentCleanup(ctx context.Context) {
	tick := time.NewTicker(loopTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			l.retryLoopAttachmentRemovals()
		}
	}
}
