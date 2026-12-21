package discussion

import "github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"

// RemainingRounds is how many mutual rounds may still start after round when
// the cycle allows rLimit of them; agents are told this number (INV-06).
func RemainingRounds(round, rLimit int) int {
	return max(rLimit-round, 0)
}

// NextRound decides what follows once every attempt of round is terminal: a
// mutual round when at least one reply was accepted and R is not exhausted,
// otherwise the end of the cycle. It returns the round number to continue
// with, the state of the cycle and whether that state is a mutual round. It
// never restores R (INV-05).
func NextRound(round, rLimit int, current []Attempt) (nextRound int, next State, mutual bool) {
	if RoundAccepted(current) && round < rLimit {
		return round + 1, StateMutual, true
	}
	return round, StateDone, false
}

// RoundAccepted reports whether at least one attempt of the round was accepted
// as a public reply; abstentions and failures do not count.
func RoundAccepted(current []Attempt) bool {
	for _, a := range current {
		if a.State == AttemptAccepted {
			return true
		}
	}
	return false
}

// RoundComplete reports whether every attempt of the round is terminal.
func RoundComplete(current []Attempt) bool {
	for _, a := range current {
		if !a.State.IsTerminal() {
			return false
		}
	}
	return true
}

// InitialResponders keeps the candidates that gave an initial assessment in
// round 0 of the cycle (INV-07: initial assessments come before mutual
// discussion). A participant left out of round 0 by addressing never joins
// later. The candidates keep their order.
func InitialResponders(all []Attempt, candidates []string) []string {
	seen := map[string]bool{}
	for _, a := range all {
		if a.Round == 0 {
			seen[a.ParticipantID] = true
		}
	}
	out := make([]string, 0, len(candidates))
	for _, id := range candidates {
		if seen[id] {
			out = append(out, id)
		}
	}
	return out
}

// Reactors returns the candidates that may react in the next mutual round. A
// participant takes part only when another participant's reply was accepted in
// the round (INTERACTION.md: a mutual round is a reaction to other agents,
// never to oneself). When exactly one reply was accepted, that replier is left
// out; when more than one was accepted every candidate stays; when none was,
// the result is empty. The candidates keep their order.
func Reactors(current []Attempt, candidates []string) []string {
	accepted := map[string]bool{}
	for _, a := range current {
		if a.State == AttemptAccepted {
			accepted[a.ParticipantID] = true
		}
	}
	out := make([]string, 0, len(candidates))
	for _, id := range candidates {
		if len(accepted) > 1 || (len(accepted) == 1 && !accepted[id]) {
			out = append(out, id)
		}
	}
	return out
}

// MutualAction decides the launch set of the mutual round that follows a
// complete round. The set holds the candidates that gave an initial assessment
// in round 0 (see [InitialResponders]) and may react (see [Reactors]), in
// candidate order. An empty set ends the unit, so the action is ActionFinish;
// otherwise it is ActionLaunch with the ids of the set.
//
// all holds the attempts of every round, current the attempts of the round
// just completed, and candidates the participants that may run, in
// participant order.
func MutualAction(all, current []Attempt, candidates []string) threadcore.Action {
	ids := Reactors(current, InitialResponders(all, candidates))
	if len(ids) == 0 {
		return threadcore.Action{Kind: threadcore.ActionFinish}
	}
	return threadcore.Action{Kind: threadcore.ActionLaunch, Participants: ids}
}
