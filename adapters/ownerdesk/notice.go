package ownerdesk

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode"
)

// Bounds of the notices.
const (
	// MaxNoticeRunes is the longest notice: what a system shows without cutting.
	MaxNoticeRunes = 200
	// NoticesPerWindow notices are shown at most in NoticeWindow.
	NoticesPerWindow = 6
	NoticeWindow     = time.Hour
)

var (
	// ErrEmptyNotice reports a notice without a readable character.
	ErrEmptyNotice = errors.New("ownerdesk: the notice is empty")
	// ErrLongNotice reports a notice longer than [MaxNoticeRunes].
	ErrLongNotice = errors.New("ownerdesk: the notice is too long")
	// ErrNoScreen reports a computer that shows no notices: no graphical session or no program for them.
	ErrNoScreen = errors.New("ownerdesk: this computer shows no notices")
)

// noticeTitle is who the notice is from; the assistant cannot change it.
const noticeTitle = "Breans"

// noticeScript is the whole AppleScript: the title and the text reach it as arguments and are never read as a script.
const noticeScript = "on run argv\ndisplay notification (item 2 of argv) with title (item 1 of argv)\nend run"

// NoticeText makes text one line without control characters, or refuses it.
func NoticeText(text string) (string, error) {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}), " ")
	switch {
	case text == "":
		return "", ErrEmptyNotice
	case len([]rune(text)) > MaxNoticeRunes:
		return "", ErrLongNotice
	}
	return text, nil
}

// noticeCommand is the program of a system that shows a notice, with its arguments. The text is one argument after the last option.
func noticeCommand(goos, text string) (program string, args []string, ok bool) {
	switch goos {
	case "darwin":
		return "/usr/bin/osascript", []string{"-e", noticeScript, noticeTitle, text}, true
	case "linux":
		// The body of a notice may be read as markup.
		return "notify-send", []string{"--app-name=" + noticeTitle, "--", noticeTitle, strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)}, true
	}
	return "", nil, false
}

// Notify hands text, made by [NoticeText], to the notices of the system. Whether they are shown is the owner's setting of the system.
func Notify(ctx context.Context, text string) error {
	program, args, ok := noticeCommand(runtime.GOOS, text)
	if !ok {
		return ErrNoScreen
	}
	ctx, done := context.WithTimeout(ctx, 15*time.Second)
	defer done()
	if err := exec.CommandContext(ctx, program, args...).Run(); err != nil { //nolint:gosec // a fixed program; the text is one argument
		return errors.Join(ErrNoScreen, err)
	}
	return nil
}
