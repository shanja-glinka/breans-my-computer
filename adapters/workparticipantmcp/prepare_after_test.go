package workparticipantmcp

import "testing"

// TestPrepareSchemaTakesTheAfterOfAPart: a delegate part may carry the numbers of the earlier parts it follows (IMPL-070, D-126),
// and a part without them stays valid; a negative or fractional number and a non-list are refused.
func TestPrepareSchemaTakesTheAfterOfAPart(t *testing.T) {
	t.Parallel()
	prepare := func(part string) []byte {
		return []byte(`{"request_id":"r1","action":{"action":"delegate","parts":[{"goal":"a","assigneeId":"","role":"builder"},` + part + `]}}`)
	}
	for name, c := range map[string]struct {
		part string
		ok   bool
	}{
		"no after":     {`{"goal":"b","assigneeId":"","role":"tester"}`, true},
		"null after":   {`{"goal":"b","assigneeId":"","role":"tester","after":null}`, true},
		"after a part": {`{"goal":"b","assigneeId":"","role":"tester","after":[0]}`, true},
		"negative":     {`{"goal":"b","assigneeId":"","role":"tester","after":[-1]}`, false},
		"fraction":     {`{"goal":"b","assigneeId":"","role":"tester","after":[0.5]}`, false},
		"not a list":   {`{"goal":"b","assigneeId":"","role":"tester","after":0}`, false},
		"strings":      {`{"goal":"b","assigneeId":"","role":"tester","after":["x"]}`, false},
		"unknown key":  {`{"goal":"b","assigneeId":"","role":"tester","before":[0]}`, false},
	} {
		if got := validSchemaArguments(prepare(c.part), prepareSchema()); got != c.ok {
			t.Errorf("%s: valid = %v, want %v", name, got, c.ok)
		}
	}
}

// TestPrepareSchemaTakesARetask: the action of the cooperator that rewrites the goal of a task nobody has started names the task in
// itemId and carries the new goal in text (IMPL-070, D-126); the enum of the actions names it and an action it does not know is refused.
func TestPrepareSchemaTakesARetask(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action string
		ok     bool
	}{
		"retask":          {`{"action":"retask","itemId":"task-1","text":"the new goal"}`, true},
		"retask, no revs": {`{"action":"retask","itemId":"task-1","text":"the new goal","assignments":null}`, true},
		"unknown action":  {`{"action":"retask_all","itemId":"task-1","text":"x"}`, false},
	} {
		raw := []byte(`{"request_id":"r1","action":` + c.action + `}`)
		if got := validSchemaArguments(raw, prepareSchema()); got != c.ok {
			t.Errorf("%s: valid = %v, want %v", name, got, c.ok)
		}
	}
}
