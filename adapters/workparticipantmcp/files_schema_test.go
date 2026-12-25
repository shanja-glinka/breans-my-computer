package workparticipantmcp

import "testing"

// The files of an action are offered only while the computer takes them: without the flag the schema is the one of before, so a field the
// agent was never told of is refused; with it an entry names a path or an id and a name, never a size, a digest or an id of the host.
func TestFilesAreInTheToolSchemaOnlyWhenTheComputerTakesThem(t *testing.T) {
	call := func(files string) []byte {
		return []byte(`{"request_id":"r1","action":{"action":"submit","text":"done","files":` + files + `}}`)
	}
	withFiles, without := prepareSchemaWith(true), prepareSchemaWith(false)
	for name, c := range map[string]struct {
		files string
		on    bool
		off   bool
	}{
		"a path":            {`[{"path":"reports/check.txt"}]`, true, false},
		"an id and a name":  {`[{"id":"abc","name":"x.txt"}]`, true, false},
		"none":              {`null`, true, false},
		"a digest":          {`[{"path":"a","sha256":"ab"}]`, false, false},
		"a host id":         {`[{"fileId":"abc"}]`, false, false},
		"a size":            {`[{"path":"a","bytes":10}]`, false, false},
		"eleven files":      {`[{"path":"1"},{"path":"2"},{"path":"3"},{"path":"4"},{"path":"5"},{"path":"6"},{"path":"7"},{"path":"8"},{"path":"9"},{"path":"10"},{"path":"11"}]`, false, false},
		"an empty path":     {`[{"path":""}]`, false, false},
		"files as a string": {`"a.txt"`, false, false},
	} {
		if got := validSchemaArguments(call(c.files), withFiles); got != c.on {
			t.Errorf("%s with files: %v, want %v", name, got, c.on)
		}
		if got := validSchemaArguments(call(c.files), without); got != c.off {
			t.Errorf("%s without files: %v, want %v", name, got, c.off)
		}
	}
	if validSchemaArguments(call(`null`), without) {
		t.Error("the old schema names a files member")
	}
}
