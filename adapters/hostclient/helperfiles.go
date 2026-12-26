package hostclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// SendHelperFile streams size bytes of body, whose sha256 (hex) is sha, as the file ordinal of the helper result of the live turn
// attemptID under fence (D-221 item 5). An Orchestrator that does not serve the route answers [ErrWorkFilesUnsupported].
func (c *WorkFiles) SendHelperFile(ctx context.Context, attemptID string, fence int64, ordinal int, name string, body io.Reader, size int64, sha string) error {
	declared, err := hex.DecodeString(sha)
	if err != nil || len(declared) != sha256.Size || size < 1 || size > workfilesv1.MaxFileBytes || fence < 1 ||
		ordinal < 0 || ordinal >= workfilesv1.MaxHelperUploads || !workfilesv1.ValidFileID(attemptID) || !workfilesv1.ValidHelperName(name) {
		return errors.New("helper file upload needs a turn, a name, a size within the limit and a sha256")
	}
	q := neturl.Values{}
	q.Set(workfilesv1.QueryFence, strconv.FormatInt(fence, 10))
	q.Set(workfilesv1.QueryName, name)
	q.Set(workfilesv1.QueryOrdinal, strconv.Itoa(ordinal))
	url := c.callTarget(c.base+workfilesv1.HostPath(c.hostID, attemptID), q)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("build helper file upload: %w", err)
	}
	if err := c.signer.SignStream(req, workfilesv1.RouteClass, declared); err != nil {
		return fmt.Errorf("sign helper file upload: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	raw, err := c.stream.Put(ctx, req.URL.String(), req.Header, body, size)
	if err != nil {
		return fmt.Errorf("upload helper file: %w", notSupported(err))
	}
	var out workfilesv1.HelperPutResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("decode helper file receipt: %w", err)
	}
	return wire.CheckVersion(out.V)
}
