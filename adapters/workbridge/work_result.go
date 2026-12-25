package workbridge

import (
	"encoding/json"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// resultRoom is what an answer keeps for everything around the list of the changes.
const resultRoom = workbridgev1.MaxFolderAnswerBytes - 2<<10

// wireResult converts the changes of a result and makes them fit one answer: the diffs of the last files go first, then the last files.
func wireResult(c workstate.ResultChanges) *workbridgev1.ResultChanges {
	out := &workbridgev1.ResultChanges{Version: c.Version, Total: c.Total, Files: make([]workbridgev1.ResultFile, 0, len(c.Files))}
	size := 0
	sizes := make([]int, 0, len(c.Files))
	for _, f := range c.Files {
		w := workbridgev1.ResultFile{
			Path: f.Path, Kind: f.Kind, Added: f.Added, Removed: f.Removed, Binary: f.Binary, Secret: f.Secret, Truncated: f.Truncated, Patch: f.Patch,
		}
		out.Files = append(out.Files, w)
		sizes = append(sizes, encodedSize(w))
		size += sizes[len(sizes)-1]
	}
	for i := len(out.Files) - 1; i >= 0 && size > resultRoom; i-- {
		if out.Files[i].Patch == "" {
			continue
		}
		size -= sizes[i]
		out.Files[i].Patch, out.Files[i].Truncated = "", true
		sizes[i] = encodedSize(out.Files[i])
		size += sizes[i]
	}
	for len(out.Files) > 0 && size > resultRoom {
		size -= sizes[len(out.Files)-1]
		out.Files = slices.Delete(out.Files, len(out.Files)-1, len(out.Files))
	}
	return out
}

func encodedSize(f workbridgev1.ResultFile) int {
	raw, err := json.Marshal(f)
	if err != nil {
		return resultRoom + 1
	}
	return len(raw) + 1
}
