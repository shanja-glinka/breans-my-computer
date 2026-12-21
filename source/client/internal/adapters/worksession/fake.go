package worksession

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// FakeSessionCommand is the subcommand of the host binary that runs the
// fake interactive agent of a fake host (HOST_FAKE): it reads lines, answers
// with a fixed acknowledgement and never executes what it reads.
const FakeSessionCommand = "fake-session"

// The bracketed paste of a terminal: the mode the fake asks for and the marks around a pasted text.
const (
	bracketedPasteOn = "\x1b[?2004h"
	pasteStart       = "\x1b[200~"
	pasteEnd         = "\x1b[201~"
)

// title sets the terminal title (OSC 2); the session uses it only to
// confirm that it waits for input.
func title(w io.Writer, t string) { _, _ = fmt.Fprintf(w, "\x1b]2;%s\x07", t) }

// RunFake is the fake interactive agent. It prints its agent, confirms
// waiting for input, echoes a fixed answer for each non-empty line (the
// task arrives as the first typed line), treats
// Ctrl+C as an interrupt of the current answer and ends on "/exit". No
// model, tool or shell is used; nothing it reads is executed.
func RunFake(args []string, in io.Reader, out io.Writer) int {
	fs := flag.NewFlagSet(FakeSessionCommand, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agent := fs.String("agent", "agent", "agent name")
	askTrust := fs.Bool("ask-trust", false, "ask a first-run folder trust question before the prompt")
	exitUnread := fs.Duration("exit-unread", 0, "show the prompt, read nothing and exit after this long (a CLI that quits while input waits)")
	format := fs.String("journal-format", "", "write the session journal of this CLI (codex or claude)")
	journalRoot := fs.String("journal", "", "the CLI's journal directory")
	cwd := fs.String("cwd", "", "the session's work folder")
	nativeID := fs.String("native-id", "", "the native session id")
	resume := fs.Bool("resume", false, "continue the native session (its journal must exist)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var journal *fakeJournal
	if *format != "" && *journalRoot != "" {
		var err error
		if journal, err = openFakeJournal(*format, *journalRoot, *cwd, *nativeID, *resume); err != nil {
			_, _ = fmt.Fprintf(out, "fake agent: %v\n", err)
			return 1
		}
		defer journal.close()
	}
	if *exitUnread > 0 {
		_, _ = fmt.Fprintf(out, "Breans fake agent «%s» (no model is called)\n", *agent)
		title(out, AwaitingInputTitle)
		_, _ = fmt.Fprint(out, "› ")
		time.Sleep(*exitUnread)
		_, _ = fmt.Fprint(out, "\nfake agent: exiting without reading its input\n")
		return 0
	}
	interrupts := make(chan os.Signal, 4)
	signal.Notify(interrupts, syscall.SIGINT)
	defer signal.Stop(interrupts)
	_, _ = fmt.Fprintf(out, "Breans fake agent «%s» (no model is called)\n", *agent)
	// Like a real CLI, the fake asks for bracketed paste: an input the host pastes is one message even when it has several
	// lines (the text of a chat message and the scope note after it), not one turn per line (IMPL-077).
	_, _ = fmt.Fprint(out, bracketedPasteOn)
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64<<10), 64<<10)
		var paste []string
		for scanner.Scan() {
			line := scanner.Text()
			if paste == nil && !strings.Contains(line, pasteStart) {
				lines <- line
				continue
			}
			paste = append(paste, line)
			if strings.Contains(line, pasteEnd) {
				lines <- strings.NewReplacer(pasteStart, "", pasteEnd, "").Replace(strings.Join(paste, "\n"))
				paste = nil
			}
		}
	}()
	// Like a real CLI's first run in a new folder: nothing but y continues.
	for *askTrust {
		_, _ = fmt.Fprint(out, "Do you trust this folder? (y/n) ")
		line, ok := <-lines
		if !ok {
			return 0
		}
		if strings.TrimSpace(line) == "y" {
			break
		}
		_, _ = fmt.Fprint(out, "Not trusted; answer y to continue.\n")
	}
	for {
		title(out, AwaitingInputTitle)
		_, _ = fmt.Fprint(out, "› ")
		select {
		case <-interrupts:
			_, _ = fmt.Fprint(out, "^C\n")
			continue
		case line, ok := <-lines:
			if !ok {
				return 0
			}
			title(out, "breans:working")
			line = strings.TrimSpace(strings.ReplaceAll(line, "\r", "\n"))
			if line == "" {
				continue
			}
			if line == "/exit" {
				_, _ = fmt.Fprint(out, "Session ended by the agent.\n")
				return 0
			}
			journal.start(line)
			reply, interrupted := answer(out, line, interrupts)
			journal.finish(reply, interrupted)
		}
	}
}

// answer prints a short acknowledgement after a delay an interrupt cancels;
// it returns the answer, or that the turn was interrupted.
func answer(out io.Writer, text string, interrupts <-chan os.Signal) (string, bool) {
	select {
	case <-interrupts:
		_, _ = fmt.Fprint(out, "^C interrupted\n")
		return "", true
	case <-time.After(150 * time.Millisecond):
		first, _, _ := strings.Cut(text, "\n")
		reply := fmt.Sprintf("fake agent: received %q", first)
		_, _ = fmt.Fprintln(out, reply)
		return reply, false
	}
}
