package orchestration

import (
	"slices"
	"strings"
)

// Candidate is one ready job considered by the assigner inside one allowance
// group. Cost is the estimated cost in the group's own units; costs of
// different groups are never added (MSA-A07).
type Candidate struct {
	JobID       string
	FairnessKey string
	Class       string
	Cost        int64
}

// FairnessState is the persisted deficit of one (fairness key, class) pair.
// The empty class holds the deficit of the key itself.
type FairnessState struct {
	Key     string
	Class   string
	Deficit int64
}

// DRR is deficit round robin over two levels: first the fairness key (budget
// owner, so many queues of one person do not multiply the weight, MSA-T15),
// then the class inside the key. Quantum and class weights come from
// configuration (OQ-13); an ambient participant never chooses them.
type DRR struct {
	Quantum      int64
	ClassWeights map[string]int64
}

type slot struct{ key, class string }

type queue struct {
	name string
	cost int64
}

// Pick chooses the next candidate among cands, which must be ordered oldest
// first inside each (key, class). deficits are the persisted deficits; the
// result carries the new deficit of every pair with a candidate. Pairs
// absent from cands keep their deficit: a batch may miss a key only because
// another replica holds its jobs. ok is false only when cands is empty.
func (d DRR) Pick(cands []Candidate, deficits []FairnessState) (Candidate, []FairnessState, bool) {
	if len(cands) == 0 {
		return Candidate{}, nil, false
	}
	quantum := max(d.Quantum, 1)
	state := map[slot]int64{}
	for _, f := range deficits {
		state[slot{f.Key, f.Class}] = f.Deficit
	}
	heads := map[slot]Candidate{}
	var keys []string
	for _, c := range cands {
		s := slot{c.FairnessKey, c.Class}
		if _, ok := heads[s]; ok {
			continue
		}
		heads[s] = c
		if !slices.Contains(keys, c.FairnessKey) {
			keys = append(keys, c.FairnessKey)
		}
	}
	outer := make([]queue, 0, len(keys))
	for _, k := range keys {
		cost := int64(-1)
		for s, c := range heads {
			if s.key == k && (cost < 0 || c.Cost < cost) {
				cost = c.Cost
			}
		}
		outer = append(outer, queue{k, cost})
	}
	key := d.pick(outer, state, func(name string) slot { return slot{name, ""} }, func(string) int64 { return quantum })
	var inner []queue
	for s, c := range heads {
		if s.key == key {
			inner = append(inner, queue{s.class, c.Cost})
		}
	}
	class := d.pick(inner, state, func(name string) slot { return slot{key, name} }, func(name string) int64 { return quantum * d.weight(name) })
	chosen := heads[slot{key, class}]
	// The key pays the class head it actually runs, not the estimate used to
	// order the keys.
	for _, q := range outer {
		if q.name == key {
			state[slot{key, ""}] += q.cost - chosen.Cost
		}
	}
	out := make([]FairnessState, 0, len(state))
	for s, v := range state {
		if slices.Contains(keys, s.key) {
			out = append(out, FairnessState{Key: s.key, Class: s.class, Deficit: max(v, 0)})
		}
	}
	slices.SortFunc(out, func(a, b FairnessState) int {
		if c := strings.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		return strings.Compare(a.Class, b.Class)
	})
	return chosen, out, true
}

func (d DRR) weight(class string) int64 {
	if w, ok := d.ClassWeights[class]; ok && w > 0 {
		return w
	}
	return 1
}

// pick runs one DRR round over queues: it adds the minimal number of whole
// quanta to every queue so that at least one head fits, takes the queue with
// the largest surplus (ties by name) and charges its head cost.
func (DRR) pick(queues []queue, state map[slot]int64, at func(string) slot, quantum func(string) int64) string {
	slices.SortFunc(queues, func(a, b queue) int { return strings.Compare(a.name, b.name) })
	rounds := int64(-1)
	for _, q := range queues {
		need, r := q.cost-state[at(q.name)], int64(0)
		if need > 0 {
			r = (need + quantum(q.name) - 1) / quantum(q.name)
		}
		if rounds < 0 || r < rounds {
			rounds = r
		}
	}
	best, surplus := "", int64(-1)
	for _, q := range queues {
		s := at(q.name)
		state[s] += rounds * quantum(q.name)
		if left := state[s] - q.cost; left >= 0 && left > surplus {
			best, surplus = q.name, left
		}
	}
	for _, q := range queues {
		if q.name == best {
			state[at(best)] -= q.cost
		}
	}
	return best
}
