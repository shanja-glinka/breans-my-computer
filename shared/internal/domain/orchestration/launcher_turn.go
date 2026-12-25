package orchestration

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
)

// TurnSchemeV1 marks a host journal record whose launcher turn id is [LauncherTurn] of its
// attempt: the host may prove such a turn's end by itself after a restart (IMPL-059 B7).
const TurnSchemeV1 = "v1"

// LauncherTurn is the launcher turn (unit) id of the model run of one attempt, the first 32
// hex digits of sha256("breans-turn-v1:" + attempt id + ":" + fence). It is derived, not
// drawn, so that the host journal needs no extra field to find the unit after a restart.
// Only the run of the model gets it: version probes, quota probes, work sessions and
// instrumental tasks keep random ids and are never proven this way.
func LauncherTurn(attemptID string, fence int64) string {
	sum := sha256.Sum256([]byte("breans-turn-v1:" + attemptID + ":" + strconv.FormatInt(fence, 10)))
	return hex.EncodeToString(sum[:])[:32]
}
