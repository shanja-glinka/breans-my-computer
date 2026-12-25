package workfilesv1

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// The stream of a file of a helper result (D-221 item 5): the owner's computer PUTs a file too large for the result to the
// Orchestrator before it sends the result, the Orchestrator proves that the signing host runs that turn now and adds the authority
// and the task it built, and Core stores the bytes once under the turn and the ordinal of the file. Messenger then attaches the
// stored file to the result by the same facts. On the host route it is the file route itself ([HostPath]) with the attempt id in
// the place of the file id and [QueryOrdinal] in the query, so the proxy in front of the Orchestrator takes it as any file.
const (
	// CoreHelperPathPrefix starts the path on the Core route; the attempt id and the ordinal follow.
	CoreHelperPathPrefix = wire.MachinePathPrefix + "helper:files/"
	// QueryOrdinal carries, on the host route, the ordinal of the file in the turn; its presence says the PUT is a helper file.
	QueryOrdinal = "ordinal"
	// QueryFence carries the fence of the computer's live attempt on the host route.
	QueryFence = "fence"
	// QueryName carries the name of the file.
	QueryName = "name"
	// QueryTask carries, on the Core route only, the task of the turn as the Orchestrator read it.
	QueryTask = "task"
	// MaxHelperUploads bounds the files Core takes of one turn: the files one helper result may send (loopv1.HelperFilesMax,
	// which a test keeps equal), each tried once. The ordinal of a file is below it.
	MaxHelperUploads = 4
	// MaxHelperNameBytes bounds the name of a file.
	MaxHelperNameBytes = 512
)

// HelperPutResponse answers an accepted upload of a helper file. Replayed is true when the same bytes were already stored.
type HelperPutResponse struct {
	wire.Header
	Replayed bool `json:"replayed"`
}

// ValidHelperName reports whether name is the name of one file: bounded valid text without control characters or path
// separators.
func ValidHelperName(name string) bool {
	return name != "" && len(name) <= MaxHelperNameBytes && utf8.ValidString(name) && name != "." && name != ".." &&
		!strings.ContainsAny(name, `/\`) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// CoreHelperTarget is the path and query of one upload on the Core route, the target the machine assertion signs.
func CoreHelperTarget(attemptID string, ordinal int, a Authority, taskID, name string) string {
	q := a.Query()
	q.Set(QueryTask, taskID)
	q.Set(QueryName, name)
	return CoreHelperPathPrefix + url.PathEscape(attemptID) + "/" + strconv.Itoa(ordinal) + "?" + q.Encode()
}
