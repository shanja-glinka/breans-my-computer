package main

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/testsupport/inmemoryhttp"
)

// The checked copy has one path before and after its install, so every consumer that took the path at start (adapters, the login
// flow, the Work session launcher) works the moment the background install ends (D-173 item 7). An interrupted earlier install
// leaves a hidden staging directory; the next install drops it, and the download reports its progress.
func TestPlannedCLICopyPathIsTheInstalledPathAndStaleDownloadsGo(t *testing.T) {
	archive := cliPackage(t)
	hash := sha512.Sum512(archive)
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second, Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}}
	l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(hash[:]))
	installer := personalupdate.CLIInstaller{Layout: l, Builtin: keys, Download: registryDownload(client)}
	ctx := context.Background()

	plan, err := installer.Plan(ctx, version, clisupport.Claude)
	if err != nil || plan.Installed || plan.Bin == "" || plan.Version != clisupport.Install(clisupport.Claude) {
		t.Fatalf("plan before the install: %+v, %v", plan, err)
	}
	if _, err := os.Lstat(plan.Bin); !os.IsNotExist(err) {
		t.Fatalf("nothing is downloaded by a plan: %v", err)
	}

	// What a killed program leaves behind: a hidden staging directory with a partial tarball.
	parent := filepath.Join(l.Home, "cli", clisupport.Claude)
	stale := filepath.Join(parent, "."+plan.Version+"-123456")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, ".tarball-1"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	var done, total int64
	installer.Progress = func(d, tot int64) { done, total = d, tot }
	r := installer.Execute(ctx, version, clisupport.Claude)
	if r.Path != plan.Bin || !r.Status.Managed {
		t.Fatalf("installed path %q differs from the planned %q: %+v", r.Path, plan.Bin, r.Status)
	}
	if total != int64(len(archive)) || done != total {
		t.Fatalf("progress done=%d total=%d, want the whole %d bytes", done, total, len(archive))
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("the interrupted download stayed: %v", err)
	}

	again, err := installer.Plan(ctx, version, clisupport.Claude)
	if err != nil || !again.Installed || again.Bin != plan.Bin {
		t.Fatalf("plan after the install: %+v, %v", again, err)
	}
}

// A failed download leaves nothing behind and the plan still says not installed, so the program tries again.
func TestFailedCLIDownloadLeavesNothingAndPlansAgain(t *testing.T) {
	l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(make([]byte, sha512.Size)))
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(cliPackage(t)) }))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second, Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}}
	installer := personalupdate.CLIInstaller{Layout: l, Builtin: keys, Download: registryDownload(client)}
	if r := installer.Execute(context.Background(), version, clisupport.Claude); r.Path != "" {
		t.Fatalf("a wrong checksum installed: %+v", r)
	}
	plan, err := installer.Plan(context.Background(), version, clisupport.Claude)
	if err != nil || plan.Installed {
		t.Fatalf("plan after the failure: %+v, %v", plan, err)
	}
	entries, err := os.ReadDir(filepath.Join(l.Home, "cli", clisupport.Claude))
	if err != nil || len(entries) != 0 {
		t.Fatalf("left behind: %v, %v", entries, err)
	}
}

// resumeFixture is a registry that serves one package through a per-request script and records the Range header of each request.
type resumeFixture struct {
	archive   []byte
	installer personalupdate.CLIInstaller
	dir       string
	version   string

	mu     sync.Mutex
	ranges []string
}

func (f *resumeFixture) seenRanges() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ranges...)
}

// newResumeFixture serves the package by serve (request number from 1) and installs it with resumable downloads and a short stall timeout.
func newResumeFixture(t *testing.T, integrity []byte, serve func(f *resumeFixture, n int, w http.ResponseWriter, r *http.Request)) *resumeFixture {
	t.Helper()
	f := &resumeFixture{archive: cliPackage(t)}
	if integrity == nil {
		hash := sha512.Sum512(f.archive)
		integrity = hash[:]
	}
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.ranges = append(f.ranges, r.Header.Get("Range"))
		n := len(f.ranges)
		f.mu.Unlock()
		serve(f, n, w, r)
	}))
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}}
	l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(integrity))
	f.version = version
	f.dir = filepath.Join(l.Home, "cli", clisupport.Claude)
	f.installer = personalupdate.CLIInstaller{Layout: l, Builtin: keys, DownloadFrom: registryDownloadFrom(client), StallTimeout: 300 * time.Millisecond}
	return f
}

// cutOff sends the first half of the package under the full Content-Length and drops the connection, as a broken link does.
func cutOff(f *resumeFixture, w http.ResponseWriter) {
	w.Header().Set("Content-Length", strconv.Itoa(len(f.archive)))
	_, _ = w.Write(f.archive[:len(f.archive)/2])
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

// partials lists the hidden partial package downloads kept in the executor's directory.
func (f *resumeFixture) partials(t *testing.T) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []os.DirEntry
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			out = append(out, e)
		}
	}
	return out
}

// An interrupted download keeps its bytes; the next attempt continues with a Range request from where it stopped, the progress
// continues from that offset, and the installed copy passes the whole-file digest of the signed list.
func TestInterruptedCLIDownloadResumesWithRange(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			cutOff(f, w)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.archive))
	})
	half := int64(len(f.archive) / 2)
	var progress [][2]int64
	f.installer.Progress = func(done, total int64) { progress = append(progress, [2]int64{done, total}) }

	err := f.installer.Install(context.Background(), f.version, clisupport.Claude)
	if err == nil || strings.Contains(personalupdate.CLIRetryReason(clisupport.Claude, err), "PATH") {
		t.Fatalf("an interrupted download must fail without the PATH text: %v", err)
	}
	if reason := personalupdate.CLIRetryReason(clisupport.Claude, err); !strings.Contains(reason, "повторит попытку сама") || !strings.Contains(reason, personalupdate.CLIManualCommand(clisupport.Claude)) {
		t.Fatalf("retry text: %q", reason)
	}
	parts := f.partials(t)
	if info, ierr := os.Stat(filepath.Join(f.dir, parts[0].Name())); len(parts) != 1 || ierr != nil || info.Size() != half {
		t.Fatalf("the partial download was not kept: %v, %v", parts, ierr)
	}

	progress = nil
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err != nil {
		t.Fatalf("the resumed download failed: %v", err)
	}
	if got := f.seenRanges(); len(got) != 2 || got[0] != "" || got[1] != "bytes="+strconv.FormatInt(half, 10)+"-" {
		t.Fatalf("requests: %q", got)
	}
	if len(progress) == 0 || progress[0] != [2]int64{half, int64(len(f.archive))} || progress[len(progress)-1][0] != int64(len(f.archive)) {
		t.Fatalf("progress did not continue from the offset: %v", progress)
	}
	if left := f.partials(t); len(left) != 0 {
		t.Fatalf("the finished download stayed: %v", left)
	}
	if plan, err := f.installer.Plan(context.Background(), f.version, clisupport.Claude); err != nil || !plan.Installed {
		t.Fatalf("not installed: %+v, %v", plan, err)
	}
}

// A download that stops delivering fails by the stall timeout, not by a total deadline, says so, and keeps what it received.
func TestStalledCLIDownloadFailsAndKeepsThePart(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(f.archive)))
			_, _ = w.Write(f.archive[:len(f.archive)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.archive))
	})
	start := time.Now()
	err := f.installer.Install(context.Background(), f.version, clisupport.Claude)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("a stalled download must fail soon: %v after %v", err, time.Since(start))
	}
	if reason := personalupdate.CLIRetryReason(clisupport.Claude, err); !strings.Contains(reason, "остановилось") || strings.Contains(reason, "PATH") {
		t.Fatalf("stall text: %q", reason)
	}
	if parts := f.partials(t); len(parts) != 1 {
		t.Fatalf("the received part was not kept: %v", parts)
	}
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err != nil {
		t.Fatalf("the next attempt failed: %v", err)
	}
	if got := f.seenRanges(); len(got) != 2 || !strings.HasPrefix(got[1], "bytes=") {
		t.Fatalf("the next attempt did not resume: %q", got)
	}
}

// A slow download that keeps delivering is not cut: only a pause of the stall timeout is.
func TestSlowCLIDownloadThatKeepsDeliveringFinishes(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, _ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(f.archive)))
		for i := 0; i < len(f.archive); i += 40 {
			_, _ = w.Write(f.archive[i:min(i+40, len(f.archive))])
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	})
	f.installer.StallTimeout = 250 * time.Millisecond
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err != nil {
		t.Fatalf("a slow but steady download was cut: %v", err)
	}
}

// A server that ignores the Range header answers 200 with the whole package: the partial file is dropped and the download starts over.
func TestCLIDownloadRestartsWhenTheServerIgnoresRange(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			cutOff(f, w)
		}
		_, _ = w.Write(f.archive)
	})
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err == nil {
		t.Fatal("the first attempt must be interrupted")
	}
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err != nil {
		t.Fatalf("restart after an ignored Range failed: %v", err)
	}
	if got := f.seenRanges(); len(got) != 2 || got[1] == "" {
		t.Fatalf("the second attempt must have asked for a range: %q", got)
	}
	if left := f.partials(t); len(left) != 0 {
		t.Fatalf("stayed: %v", left)
	}
}

// A 206 whose Content-Range does not start where the request asked is refused, and the saved part stays for another try.
func TestCLIDownloadRefusesAMismatchedContentRange(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			cutOff(f, w)
		}
		w.Header().Set("Content-Range", "bytes 0-"+strconv.Itoa(len(f.archive)-1)+"/"+strconv.Itoa(len(f.archive)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(f.archive)
	})
	_ = f.installer.Install(context.Background(), f.version, clisupport.Claude)
	err := f.installer.Install(context.Background(), f.version, clisupport.Claude)
	if err == nil || len(f.partials(t)) != 1 {
		t.Fatalf("a wrong Content-Range was accepted: %v, %v", err, f.partials(t))
	}
}

// A finished file that does not match the signed digest is discarded, resumed or not, and the next attempt starts from zero.
func TestCLIDownloadWithWrongDigestIsDiscarded(t *testing.T) {
	f := newResumeFixture(t, make([]byte, sha512.Size), func(f *resumeFixture, n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			cutOff(f, w)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.archive))
	})
	_ = f.installer.Install(context.Background(), f.version, clisupport.Claude)
	err := f.installer.Install(context.Background(), f.version, clisupport.Claude)
	if err == nil || !strings.Contains(personalupdate.CLIRetryReason(clisupport.Claude, err), "Контрольная сумма") {
		t.Fatalf("a wrong digest installed: %v", err)
	}
	if left := f.partials(t); len(left) != 0 {
		t.Fatalf("the corrupt file was kept: %v", left)
	}
	_ = f.installer.Install(context.Background(), f.version, clisupport.Claude)
	if got := f.seenRanges(); len(got) != 3 || got[2] != "" {
		t.Fatalf("after a discard the download must start from zero: %q", got)
	}
}

// A partial download of another version is removed by the next install; the one of the same package stays and is continued.
func TestOnlyTheSamePackagePartialSurvivesTheSweep(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			cutOff(f, w)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.archive))
	})
	_ = f.installer.Install(context.Background(), f.version, clisupport.Claude)
	own := f.partials(t)
	if len(own) != 1 {
		t.Fatalf("no partial: %v", own)
	}
	foreign := filepath.Join(f.dir, ".0.0.1-aaaaaaaaaaaa.part")
	if err := os.WriteFile(foreign, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(foreign); !os.IsNotExist(err) {
		t.Fatalf("the partial of another version stayed: %v", err)
	}
	if got := f.seenRanges(); len(got) != 2 || got[1] == "" {
		t.Fatalf("the own partial was not continued: %q", got)
	}
}

// The text of a PATH fallback and the text of an install that retries by itself are different, and only the first names PATH.
func TestCLIFailureTextsSayWhatActuallyHappens(t *testing.T) {
	fall := personalupdate.CLIFailureReason(clisupport.Codex, errors.New("x"))
	retry := personalupdate.CLIRetryReason(clisupport.Codex, errors.New("x"))
	if !strings.Contains(fall, "PATH") || strings.Contains(retry, "PATH") || !strings.Contains(retry, personalupdate.CLIManualCommand(clisupport.Codex)) {
		t.Fatalf("fallback %q, retry %q", fall, retry)
	}
}

// A saved part that is already the whole package (the program died between the last byte and the digest check) is answered with 416
// and installs after the digest check, without a second download.
func TestCompleteSavedPartInstallsFromARangeRefusal(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			cutOff(f, w)
		}
		w.Header().Set("Content-Range", "bytes */"+strconv.Itoa(len(f.archive)))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
	})
	_ = f.installer.Install(context.Background(), f.version, clisupport.Claude)
	parts := f.partials(t)
	if len(parts) != 1 {
		t.Fatalf("no partial: %v", parts)
	}
	if err := os.WriteFile(filepath.Join(f.dir, parts[0].Name()), f.archive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err != nil {
		t.Fatalf("a complete saved part was not installed: %v", err)
	}
}

func TestParseContentRange(t *testing.T) {
	for _, c := range []struct {
		in           string
		first, total int64
		ok           bool
	}{
		{"bytes 100-199/200", 100, 200, true},
		{"bytes 100-199/*", 100, 0, true},
		{"bytes */200", -1, 200, true},
		{"", 0, 0, false},
		{"items 1-2/3", 0, 0, false},
		{"bytes x-2/3", 0, 0, false},
		{"bytes 1-2", 0, 0, false},
	} {
		first, total, ok := parseContentRange(c.in)
		if first != c.first || total != c.total || ok != c.ok {
			t.Errorf("%q: %d %d %v", c.in, first, total, ok)
		}
	}
}

// A partial answer is accepted only when both ends of its range and the whole size agree with the saved offset and with each other
// (D-180): a tail that stops before the end, or a total below what the body holds, is a different package whatever its checksum says.
func TestCLIDownloadRefusesAPartialAnswerWhoseEndsDisagree(t *testing.T) {
	for name, header := range map[string]func(offset, total int) string{
		"the range stops short":        func(offset, total int) string { return fmt.Sprintf("bytes %d-%d/%d", offset, total-2, total) },
		"the total is below the range": func(offset, total int) string { return fmt.Sprintf("bytes %d-%d/%d", offset, total-1, total-1) },
		"the total is unknown":         func(offset, total int) string { return fmt.Sprintf("bytes %d-%d/*", offset, total-1) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, _ *http.Request) {
				if n == 1 {
					cutOff(f, w)
				}
				offset := len(f.archive) / 2
				tail := f.archive[offset:]
				w.Header().Set("Content-Range", header(offset, len(f.archive)))
				w.Header().Set("Content-Length", strconv.Itoa(len(tail)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(tail)
			})
			_ = f.installer.Install(context.Background(), f.version, clisupport.Claude)
			if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err == nil {
				t.Fatal("the right tail under a wrong range was installed")
			}
			if plan, err := f.installer.Plan(context.Background(), f.version, clisupport.Claude); err != nil || plan.Installed {
				t.Fatalf("installed: %+v, %v", plan, err)
			}
		})
	}
}

// The installer does not rely on the transport alone: a server that announces fewer bytes for the whole package than the body holds
// leaves nothing installed and nothing kept to continue.
func TestCLIInstallerDiscardsABodyLongerThanTheAnnouncedSize(t *testing.T) {
	f := newResumeFixture(t, nil, func(f *resumeFixture, n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			cutOff(f, w)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.archive))
	})
	_ = f.installer.Install(context.Background(), f.version, clisupport.Claude)
	inner := f.installer.DownloadFrom
	f.installer.DownloadFrom = func(ctx context.Context, url string, offset int64) (personalupdate.CLIPart, error) {
		part, err := inner(ctx, url, offset)
		if offset > 0 {
			part.Total = int64(len(f.archive)) - 1
		}
		return part, err
	}
	if err := f.installer.Install(context.Background(), f.version, clisupport.Claude); err == nil {
		t.Fatal("a body longer than the announced size was installed")
	}
	if left := f.partials(t); len(left) != 0 {
		t.Fatalf("the disagreeing download was kept: %v", left)
	}
}

func TestParseContentRangeSpan(t *testing.T) {
	for _, c := range []struct {
		in                 string
		first, last, total int64
		ok                 bool
	}{
		{"bytes 100-199/200", 100, 199, 200, true},
		{"bytes 100-199/*", 0, 0, 0, false},
		{"bytes */200", 0, 0, 0, false},
		{"bytes 100-199/150", 0, 0, 0, false},
		{"bytes 200-100/300", 0, 0, 0, false},
		{"", 0, 0, 0, false},
	} {
		first, last, total, ok := parseContentRangeSpan(c.in)
		if first != c.first || last != c.last || total != c.total || ok != c.ok {
			t.Errorf("%q: %d %d %d %v", c.in, first, last, total, ok)
		}
	}
}
