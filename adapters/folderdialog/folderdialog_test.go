package folderdialog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/folderdialog"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// fakeRunner stands in for osascript: no test of this package starts a program.
type fakeRunner struct {
	res   folderdialog.Result
	err   error
	block bool
	// release, when set, holds Run until it is closed (the dialog stays open); started is closed when Run begins.
	release chan struct{}
	started chan struct{}
	calls   int
	name    string
	args    []string
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) (folderdialog.Result, error) {
	f.calls++
	f.name, f.args = name, args
	if f.started != nil {
		close(f.started)
	}
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return folderdialog.Result{}, ctx.Err()
		}
		return f.res, f.err
	}
	if f.block {
		<-ctx.Done()
		return folderdialog.Result{}, ctx.Err()
	}
	return f.res, f.err
}

func TestPickReturnsTheChosenFolder(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/Users/a/proj/\n": "/Users/a/proj",
		"/Users/a/proj\n":  "/Users/a/proj",
		"/\n":              "/",
	} {
		f := &fakeRunner{res: folderdialog.Result{Stdout: in}}
		got, err := folderdialog.NewWith("darwin", f).Pick(context.Background())
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
		if f.name != "osascript" || len(f.args) != 2 || f.args[0] != "-e" {
			t.Errorf("ran %s %v", f.name, f.args)
		}
	}
}

func TestPickMapsCancelAndEverythingElse(t *testing.T) {
	t.Parallel()
	cancelled := folderdialog.Result{ExitCode: 1, Stderr: "execution error: User canceled. (-128)\n"}
	failed := folderdialog.Result{ExitCode: 1, Stderr: "execution error: Application isn't running. (-600)\n"}
	cases := []struct {
		name string
		f    *fakeRunner
		want error
	}{
		{"cancel", &fakeRunner{res: cancelled}, workstate.ErrDialogCancelled},
		{"no session", &fakeRunner{res: failed}, workstate.ErrDialogUnavailable},
		{"no osascript", &fakeRunner{err: errors.New("executable file not found")}, workstate.ErrDialogUnavailable},
		{"empty answer", &fakeRunner{res: folderdialog.Result{Stdout: "\n"}}, workstate.ErrDialogUnavailable},
		{"relative answer", &fakeRunner{res: folderdialog.Result{Stdout: "proj\n"}}, workstate.ErrDialogUnavailable},
	}
	for _, c := range cases {
		path, err := folderdialog.NewWith("darwin", c.f).Pick(context.Background())
		if !errors.Is(err, c.want) || path != "" {
			t.Errorf("%s: %q, %v, want %v", c.name, path, err, c.want)
		}
	}
}

func TestPickIsUnavailableOffMacOSAndRunsNothing(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "windows", ""} {
		f := &fakeRunner{res: folderdialog.Result{Stdout: "/home/a\n"}}
		d := folderdialog.NewWith(goos, f)
		if _, err := d.Pick(context.Background()); !errors.Is(err, workstate.ErrDialogUnavailable) || f.calls != 0 || d.Supported() {
			t.Errorf("%q: %v, calls %d, supported %v", goos, err, f.calls, d.Supported())
		}
	}
	if !folderdialog.NewWith("darwin", &fakeRunner{}).Supported() {
		t.Error("darwin is not supported")
	}
}

func TestPickErrorsNameNoPath(t *testing.T) {
	t.Parallel()
	f := &fakeRunner{res: folderdialog.Result{ExitCode: 2, Stderr: "boom /Users/a/secret", Stdout: "/Users/a/secret"}}
	_, err := folderdialog.NewWith("darwin", f).Pick(context.Background())
	if err == nil || err.Error() != workstate.ErrDialogUnavailable.Error() {
		t.Fatalf("got %v", err)
	}
}

// TestAnOpenDialogIsNotKilledByTime: the dialog has no time limit of its own. A runner that blocks until released stays open
// well past any timeout the adapter used to have, and the folder the person picks after that is returned.
func TestAnOpenDialogIsNotKilledByTime(t *testing.T) {
	t.Parallel()
	f := &fakeRunner{res: folderdialog.Result{Stdout: "/Users/a/late\n"}, release: make(chan struct{}), started: make(chan struct{})}
	type result struct {
		path string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		p, err := folderdialog.NewWith("darwin", f).Pick(context.Background())
		done <- result{p, err}
	}()
	<-f.started
	select {
	case r := <-done:
		t.Fatalf("the dialog ended while open: %+v", r)
	case <-time.After(10 * time.Millisecond): // the adapter has no timer at all, so any wait ends with the dialog still open
	}
	close(f.release)
	if r := <-done; r.err != nil || r.path != "/Users/a/late" {
		t.Fatalf("got %+v", r)
	}
}

// TestAStoppedProcessEndsTheDialog: the context of the caller still closes the dialog, and it is not reported as a choice.
func TestAStoppedProcessEndsTheDialog(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeRunner{block: true, started: make(chan struct{})}
	errc := make(chan error, 1)
	go func() {
		_, err := folderdialog.NewWith("darwin", f).Pick(ctx)
		errc <- err
	}()
	<-f.started
	cancel()
	if err := <-errc; !errors.Is(err, workstate.ErrDialogUnavailable) {
		t.Fatalf("got %v", err)
	}
}
