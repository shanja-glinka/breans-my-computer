package hostclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// genFile is a file id of the form the work files use (IMPL-084 phase 4-O4 C3).
const genFile = "3f2504e0-4f89-41d3-9a0c-000000000001"

// genFileTransport records the target of every file call and answers with the reply set for it.
type genFileTransport struct {
	targets []string
	reply   []byte
}

// Put implements WorkFileTransport.
func (tr *genFileTransport) Put(_ context.Context, url string, _ http.Header, body io.Reader, _ int64) ([]byte, error) {
	tr.targets = append(tr.targets, url)
	_, _ = io.Copy(io.Discard, body)
	return tr.reply, nil
}

// Upload implements WorkFileTransport.
func (tr *genFileTransport) Upload(_ context.Context, url string, _ http.Header, _ io.Reader, _ int64) ([]byte, error) {
	tr.targets = append(tr.targets, url)
	return tr.reply, nil
}

// DownloadWithHeader implements WorkFileTransport.
func (tr *genFileTransport) DownloadWithHeader(_ context.Context, url string, _ http.Header, _ io.Writer, _ int64) (http.Header, error) {
	tr.targets = append(tr.targets, url)
	return http.Header{}, nil
}

// genNoSign leaves the request as it is, so that the target of the call is what the test reads.
type genNoSign struct{}

// SignStream implements WorkFileSigner.
func (genNoSign) SignStream(*http.Request, string, []byte) error { return nil }

func (genNoSign) Sign(*http.Request, string) error { return nil }

func TestHelperFileUsesTheSignedRegistrationProcess(t *testing.T) {
	signer, err := NewProcessSigner(genNoSign{})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://orch.test"+hostv1.RegisterPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if err := signer.Sign(req, hostv1.RouteClass); err != nil {
		t.Fatal(err)
	}
	id := req.URL.Query().Get("processRunId")
	tr := &genFileTransport{}
	tr.reply, err = json.Marshal(workfilesv1.HelperPutResponse{Header: wire.V1()})
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewWorkFiles("http://orch.test", "host-1", tr, signer)
	if err != nil {
		t.Fatal(err)
	}
	c.BindGeneration(func() int64 { return 7 })
	if err := c.SendHelperFile(t.Context(), genFile, 1, 0, "result.xlsx", strings.NewReader("abc"), 3, abcSHA()); err != nil {
		t.Fatal(err)
	}
	target, err := neturl.Parse(tr.targets[0])
	if err != nil || id == "" || target.Query().Get("processRunId") != id || genOfLast(t, tr) != "7" {
		t.Fatalf("upload did not carry its signed registration: %v %v", target, err)
	}
}

func newGenClient(t *testing.T, tr *genFileTransport, bind func() int64) *WorkFiles {
	t.Helper()
	c, err := NewWorkFiles("http://orch.test", "host-1", tr, genNoSign{})
	if err != nil {
		t.Fatal(err)
	}
	if bind != nil {
		c.BindGeneration(bind)
	}
	return c
}

// genOfLast returns the generation the last recorded target carried in its query, "" when it carried none.
func genOfLast(t *testing.T, tr *genFileTransport) string {
	t.Helper()
	u, err := neturl.Parse(tr.targets[len(tr.targets)-1])
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get(workfilesv1.QueryHostGeneration)
}

func confirmReply(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(workfilesv1.ConfirmResponse{Header: wire.V1(), FileID: genFile, State: "delivered", Applied: true})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putReply(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(workfilesv1.PutResponse{Header: wire.V1(), FileID: genFile, MediaID: "media-1", State: "stored"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func abcSHA() string {
	sum := sha256.Sum256([]byte("abc"))
	return hex.EncodeToString(sum[:])
}

// TestEveryFileVerbCarriesTheBoundGeneration: the GET, the PUT and both POSTs of a bound client name the registration generation the host
// holds at the call, in the query the signature covers, and a re-registration is followed by the next call (IMPL-084 phase 4-O4 C3).
func TestEveryFileVerbCarriesTheBoundGeneration(t *testing.T) {
	tr := &genFileTransport{}
	gen := int64(7)
	c := newGenClient(t, tr, func() int64 { return gen })
	ctx := context.Background()
	calls := []struct {
		name string
		run  func() error
	}{
		{"get", func() error { _, err := c.Download(ctx, genFile, io.Discard, 1024); return err }},
		{"put", func() error {
			tr.reply = putReply(t)
			_, err := c.Upload(ctx, genFile, strings.NewReader("abc"), 3, abcSHA())
			return err
		}},
		{"post confirm", func() error {
			tr.reply = confirmReply(t)
			_, err := c.Confirm(ctx, genFile, true, "")
			return err
		}},
		{"post report", func() error {
			tr.reply = confirmReply(t)
			_, err := c.FailOutbound(ctx, genFile, "reason", "")
			return err
		}},
	}
	for _, call := range calls {
		if err := call.run(); err != nil {
			t.Fatalf("%s: %v", call.name, err)
		}
		if got := genOfLast(t, tr); got != "7" {
			t.Fatalf("%s carried generation %q, want 7", call.name, got)
		}
	}
	gen = 8
	tr.reply = confirmReply(t)
	if _, err := c.Confirm(ctx, genFile, true, ""); err != nil {
		t.Fatal(err)
	}
	if got := genOfLast(t, tr); got != "8" {
		t.Fatalf("after a re-registration the confirm carried generation %q, want 8", got)
	}
}

// TestUnboundOrZeroGenerationSendsNone: a client that is not bound, and one whose generation is below one, send the calls as before.
func TestUnboundOrZeroGenerationSendsNone(t *testing.T) {
	for name, bind := range map[string]func() int64{"unbound": nil, "generation zero": func() int64 { return 0 }} {
		tr := &genFileTransport{reply: confirmReply(t)}
		c := newGenClient(t, tr, bind)
		if _, err := c.Confirm(context.Background(), genFile, true, ""); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(tr.targets[0], workfilesv1.QueryHostGeneration) {
			t.Fatalf("%s sent a generation: %s", name, tr.targets[0])
		}
	}
}
