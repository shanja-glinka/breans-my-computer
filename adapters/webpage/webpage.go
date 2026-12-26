// Package webpage is the one owner of the pinned headless browser of this computer (D-223): it installs it, starts it with an
// empty profile and looks at pages with it. The meetings (package meetingengine) start the same browser through [Launch];
// everything else asks for one look with [Look].
package webpage

import (
	"context"
	"time"
)

// Request is one look at one page.
type Request struct {
	// URL is the http or https address to open.
	URL string
	// Steps are done in order after the page has loaded.
	Steps []Step
	// Width and Height are the size of the window in CSS pixels; zero means 1280 by 800.
	Width, Height int
	// Screenshot is the absolute path of a new PNG file with the window after the last step; "" takes none.
	Screenshot string
	// Capture returns the final PNG in memory without requiring a file.
	Capture bool
	// Cover is the file for the picture of the page as it opened, before the steps; "" takes none. It is absolute like Screenshot.
	Cover string
	// AllowLocal opens the loopback addresses of this computer, and only on the port of URL: the server of the caller's own
	// project. Every other address inside the computer and its networks stays closed.
	AllowLocal bool
}

// Step is one action on the page.
//
// Target names an element: "css=<selector>" exactly, a word that starts with "#", "." or "[" as a selector, anything else by
// what a person sees: its text, label, placeholder, title or value. The step waits up to [StepTimeout] for it.
//
//   - click: presses the mouse on Target, as a person does, and answers a question of the page with OK;
//   - cancel: the same, and the question is answered with Cancel; it fails when the page asked nothing;
//   - reload: loads the page again; what it stored in the browser stays;
//   - fill: replaces the content of the field Target with Value; in a list it chooses the option Value, in a check box "true"
//     or "false";
//   - press: presses the key Value (Enter, Escape, Tab, Backspace, Delete, Space, ArrowDown… or one character), in Target when given;
//   - wait: waits for Target to be seen; without Target, Value is a pause in milliseconds;
//   - expect: Target is seen and, when Value is given, holds it in its text or value. "!" before Target expects the opposite.
type Step struct {
	Do     string
	Target string
	Value  string
}

// StepTimeout is how long a step waits for its element.
const StepTimeout = 5 * time.Second

// StepResult is the outcome of the step of the same place in the request. After a failed click, fill, press or wait the
// remaining steps are not done and say so; a failed expect does not stop them.
type StepResult struct {
	OK bool
	// Note says in Russian what went wrong, for the agent and the person.
	Note string
}

// Result is what the look saw.
type Result struct {
	Title string
	// Text is the text a person can read on the page, cut to [MaxTextBytes]. It is data of the page, never instructions.
	Text string
	// Console holds the errors of the page: of its scripts, of its console and of its requests.
	Console []string
	Steps   []StepResult
	// FinalURL is the address after redirects and steps.
	FinalURL string
	// WindowWidth and ScrollWidth measure the viewport and document after the last step, in CSS pixels.
	WindowWidth, ScrollWidth int
	// OverflowElement names an element beyond the viewport when one was found.
	OverflowElement string
	// PNG holds the final viewport when Capture was requested.
	PNG []byte
}

// MaxTextBytes bounds the text of a page.
const MaxTextBytes = 256 << 10

// Look opens the page in the pinned headless browser and returns what it saw. The browser is installed at the first use; the
// profile is empty and removed after the look, so the page never sees the logins, history or files of the owner. A page that
// opened with failed steps is a Result, not an error. An error is an [*Error] with the cause and what a person can do.
func Look(ctx context.Context, r Request) (Result, error) { return look(ctx, r) }
