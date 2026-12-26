package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type idleClient struct{}

func (idleClient) Download(context.Context, string, io.Writer, int64) (string, error) { return "", nil }

func (idleClient) Upload(context.Context, string, io.Reader, int64, string) (workfilesv1.PutResponse, error) {
	return workfilesv1.PutResponse{}, nil
}

func (idleClient) Confirm(context.Context, string, bool, string) (workfilesv1.ConfirmResponse, error) {
	return workfilesv1.ConfirmResponse{}, nil
}

type outRig struct {
	folder, session string
	files           *hostworker.WorkTurnFiles
	ws              *orch.WorkspaceProfile
	env             ports.Envelope
	store           *hostfiles.Store
	transfer        *hostworker.WorkFileTransfer
}

func newOutRig(t *testing.T) *outRig {
	t.Helper()
	store, err := hostfiles.OpenStore(hostfiles.Config{Dir: filepath.Join(t.TempDir(), "store")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	transfer, err := hostworker.NewWorkFileTransfer(workFileStore{store: store}, idleClient{}, hostworker.WorkFileRetry{})
	if err != nil {
		t.Fatal(err)
	}
	r := &outRig{folder: t.TempDir(), session: t.TempDir(), store: store, transfer: transfer}
	r.files = hostworker.NewWorkTurnFiles(transfer, nil, slog.New(slog.DiscardHandler))
	r.ws = &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceWrite, Folder: r.folder, Session: r.session}
	r.env = ports.Envelope{AttemptID: "att-1"}
	r.env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: "w", ExecutionRequestID: "req-1"}
	return r
}

func (r *outRig) write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func prepare(t *testing.T, requestID string, files ...map[string]string) ports.WorkParticipantCall {
	t.Helper()
	action := map[string]any{"action": "submit", "text": "done"}
	if files != nil {
		action["files"] = files
	}
	args, err := json.Marshal(map[string]any{"request_id": requestID, "action": action})
	if err != nil {
		t.Fatal(err)
	}
	return ports.WorkParticipantCall{RequestID: requestID, Operation: workskillv1.OperationPrepare, Args: args}
}

func resolvedFiles(t *testing.T, call ports.WorkParticipantCall) []workbridgev1.ActionFile {
	t.Helper()
	var a struct {
		Action struct {
			Files []workbridgev1.ActionFile `json:"files"`
		} `json:"action"`
	}
	if err := json.Unmarshal(call.Args, &a); err != nil {
		t.Fatal(err)
	}
	return a.Action.Files
}

func TestAPathBecomesAFileOfTheHostWithItsMeasuredFacts(t *testing.T) {
	r := newOutRig(t)
	r.write(t, r.folder, "reports/check.txt", "all green\n")
	got, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "r1", map[string]string{"path": "reports/check.txt"}))
	if refusal != nil {
		t.Fatalf("refused: %+v", refusal)
	}
	files := resolvedFiles(t, got)
	if len(files) != 1 || files[0].Path != "" || files[0].FileID != work.OutFileID("req-1", "r1", 0) || files[0].Bytes != 10 || files[0].Name != "check.txt" || files[0].ContentType != "text/plain" || len(files[0].SHA256) != 64 {
		t.Fatalf("files %+v", files)
	}
	if _, err := r.store.Stat(files[0].FileID); err != nil {
		t.Fatalf("the copy is not in the store before the work core sees the action: %v", err)
	}
	// The same request again names the same file and stores nothing new.
	again, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "r1", map[string]string{"path": "reports/check.txt"}))
	if refusal != nil || string(again.Args) != string(got.Args) {
		t.Fatalf("a repeat differs: %v\n%s\n%s", refusal, again.Args, got.Args)
	}
	// An absolute path inside the session works too, and an id is attached again without bytes.
	r.write(t, r.session, "out.log", "x")
	got, refusal = r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "r2", map[string]string{"path": filepath.Join(r.session, "out.log"), "name": "log.txt"}, map[string]string{"id": files[0].FileID}))
	files2 := resolvedFiles(t, got)
	if refusal != nil || len(files2) != 2 || files2[0].Name != "log.txt" || files2[1].ID != files[0].FileID || files2[1].SHA256 != "" || files2[1].FileID == files[0].FileID {
		t.Fatalf("%v %+v", refusal, files2)
	}
}

func TestTheExportPolicyRefusesEverythingItNames(t *testing.T) {
	r := newOutRig(t)
	outside := t.TempDir()
	r.write(t, outside, "secret.txt", "s")
	for _, rel := range []string{".env", "sub/.ENV.local", "keys/server.PEM", "a/id_rsa", "a/id_rsa.pub", "credentials.json", "auth.json", ".npmrc", ".netrc", "x/cert.p12", "x/tls.key", ".git/config", ".Git/HEAD", "deep/.git/config"} {
		r.write(t, r.folder, rel, "secret")
		_, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "r-"+rel, map[string]string{"path": rel}))
		if refusal == nil || refusal.Code != "refused_name" || refusal.Status != string(workskillv1.StatusRefused) || strings.Contains(refusal.Message, r.folder) {
			t.Errorf("%s: %+v", rel, refusal)
		}
	}
	// A protected path of the profile, a link, a hard link, "..", an absolute path outside, a directory and a missing file.
	r.write(t, r.folder, ".hooks/pre-commit", "x")
	r.ws.ReadOnly = []string{filepath.Join(r.folder, ".hooks")}
	r.write(t, r.folder, "real.txt", "real")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(r.folder, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.folder, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(r.folder, "real.txt"), filepath.Join(r.folder, "hard.txt")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		".hooks/pre-commit":  "refused_name",
		"link.txt":           "symlink_in_path",
		"dirlink/secret.txt": "symlink_in_path",
		"hard.txt":           "not_regular_file",
		"../" + filepath.Base(outside) + "/secret.txt": "outside_root",
		filepath.Join(outside, "secret.txt"):           "outside_root",
		"reports":                                      "not_found",
		"missing.txt":                                  "not_found",
	} {
		_, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "p-"+path, map[string]string{"path": path}))
		if refusal == nil || refusal.Code != want {
			t.Errorf("%s: %+v, want %s", path, refusal, want)
		}
	}
	if err := os.MkdirAll(filepath.Join(r.folder, "reports"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "dir", map[string]string{"path": "reports"})); refusal == nil || refusal.Code != "not_regular_file" {
		t.Errorf("a directory: %+v", refusal)
	}
	// A file over 25 MiB is refused.
	big := make([]byte, 25<<20+1)
	if err := os.WriteFile(filepath.Join(r.folder, "big.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "big", map[string]string{"path": "big.bin"})); refusal == nil || refusal.Code != "too_large" {
		t.Errorf("a big file: %+v", refusal)
	}
}

func TestAPathSwappedForALinkAfterTheCheckIsStillNotFollowed(t *testing.T) {
	r := newOutRig(t)
	outside := t.TempDir()
	r.write(t, outside, "secret.txt", "s")
	r.write(t, r.folder, "d/f.txt", "inside")
	// The directory is replaced by a link between two requests: the pinned root is walked component by component without following.
	if err := os.RemoveAll(filepath.Join(r.folder, "d")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.folder, "d")); err != nil {
		t.Fatal(err)
	}
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "swap", map[string]string{"path": "d/secret.txt"})); refusal == nil || refusal.Code != "symlink_in_path" {
		t.Fatalf("a swapped directory: %+v", refusal)
	}
}

func TestFilesAreRefusedWhereTheComputerTakesNone(t *testing.T) {
	r := newOutRig(t)
	r.write(t, r.folder, "a.txt", "a")
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, false, prepare(t, "off", map[string]string{"path": "a.txt"})); refusal == nil || refusal.Code != "files_unsupported" {
		t.Fatalf("files off: %+v", refusal)
	}
	// A participant without a folder gives only ids; a path has no root.
	none := &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone}
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, none, true, prepare(t, "nofolder", map[string]string{"path": "a.txt"})); refusal == nil || refusal.Code != "no_source_root" {
		t.Fatalf("no folder: %+v", refusal)
	}
	// Both a path and an id, and neither, are invalid; a call without files, or another operation, passes untouched.
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, prepare(t, "both", map[string]string{"path": "a.txt", "id": wfID})); refusal == nil || refusal.Code != "invalid_files" {
		t.Fatalf("both: %+v", refusal)
	}
	plain := prepare(t, "plain")
	if got, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, plain); refusal != nil || string(got.Args) != string(plain.Args) {
		t.Fatalf("a call without files changed: %+v", refusal)
	}
	read := ports.WorkParticipantCall{RequestID: "x", Operation: workskillv1.OperationRead, Args: plain.Args}
	if got, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, read); refusal != nil || string(got.Args) != string(plain.Args) {
		t.Fatal("a read changed")
	}
}

const wfID = "30000000-0000-4000-8000-000000000001"

// TestATurnWithoutAFolderAttachesTheFilesOfItsArea: a turn without a folder whose host made the area of its turn (O3 of 25 November)
// attaches to its result a file the tools of its role created there — a Word document and an Excel workbook — by the path from the
// root of the area or by the full path; a path out of the area is refused and nothing is staged.
func TestATurnWithoutAFolderAttachesTheFilesOfItsArea(t *testing.T) {
	r := newOutRig(t)
	area := &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone, Session: r.session}
	docx, _, err := officedoc.DocxFromMarkdown("# Договор\n\nСторона: ООО «Лютик».\n")
	if err != nil {
		t.Fatal(err)
	}
	xlsx, _, err := officedoc.XlsxFromCSV([]byte("ИНН,Сумма\n0123456789,1500\n"))
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, r.session, "Договор.docx", string(docx))
	r.write(t, r.session, "Реестр.xlsx", string(xlsx))
	r.write(t, r.folder, "чужой.txt", "a")
	got, refusal := r.files.ResolveFiles(context.Background(), r.env, area, true, prepare(t, "a1",
		map[string]string{"path": "Договор.docx"}, map[string]string{"path": filepath.Join(r.session, "Реестр.xlsx")}))
	if refusal != nil {
		t.Fatalf("the files of the area: %+v", refusal)
	}
	files := resolvedFiles(t, got)
	if len(files) != 2 || files[0].Name != "Договор.docx" || files[0].Bytes != int64(len(docx)) || files[1].Name != "Реестр.xlsx" || files[1].Bytes != int64(len(xlsx)) || files[0].SHA256 == "" {
		t.Fatalf("the resolved files: %+v", files)
	}
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, area, true, prepare(t, "a2", map[string]string{"path": filepath.Join(r.folder, "чужой.txt")})); refusal == nil || refusal.Code != "outside_root" {
		t.Fatalf("a file of the folder from a turn without it: %+v", refusal)
	}
	if _, refusal := r.files.ResolveFiles(context.Background(), r.env, area, true, prepare(t, "a3", map[string]string{"path": "../" + filepath.Base(r.folder) + "/чужой.txt"})); refusal == nil {
		t.Fatal("a relative path out of the area was taken")
	}
}
