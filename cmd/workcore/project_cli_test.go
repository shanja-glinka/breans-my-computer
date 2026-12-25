package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// The program of a project works only for a participant of a Work the computer confirmed, in the folder and with the access the
// computer named; a run of another copy is not shown, and the process of a job is not started by an agent (D-223).
func TestTheProjectIsOpenOnlyToAParticipantWithItsFolder(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	turn := t.TempDir()
	store, err := projectjobs.OpenStore(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	service := &projectjobs.Service{Store: store}
	theirs, err := service.Submit(projectjobs.Request{Kind: projectjobs.KindRun, Work: "w2", Folder: "/another/copy", Script: "test"})
	if err != nil {
		t.Fatal(err)
	}
	run := func(env map[string]string, args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := runProject(context.Background(), args, &out, &errOut, docEnv{lookup: func(k string) (string, bool) { v, ok := env[k]; return v, ok }, getwd: os.Getwd},
			func() (*projectjobs.Service, error) { return service, nil })
		return code, out.String() + errOut.String()
	}
	place := func(scope, mode string) map[string]string {
		return map[string]string{roletoolexec.EnvScope: scope, roletoolexec.EnvFolderMode: mode, roletoolexec.EnvWorkFolder: folder, roletoolexec.EnvTurnDir: turn}
	}
	for name, c := range map[string]struct {
		env  map[string]string
		args []string
		say  string
	}{
		"a terminal":                  {map[string]string{}, []string{"run", "test"}, "участник Работы"},
		"a personal conversation":     {place("personal:c1:a1", "write"), []string{"run", "test"}, "участник Работы"},
		"a role without the folder":   {place("work:w1", "none"), []string{"run", "test"}, "нет доступа к папке"},
		"a run of another copy":       {place("work:w1", "read"), []string{"wait", "1"}, "запуска 1 в этой копии"},
		"a word that is no argument":  {place("work:w1", "read"), []string{"run", "test", "--shell=rm"}, "не понят"},
		"a step the browser does not": {place("work:w1", "read"), []string{"look", "dev", `--steps=[{"do":"eval","value":"x"}]`}, "eval"},
		"a page outside the project":  {place("work:w1", "read"), []string{"look", "dev", "--path=https://example.com"}, "начинается с /"},
		"the process of a job":        {place("work:w1", "write"), []string{"exec", "1", projectFromCore}, "только ядро"},
	} {
		if code, said := run(c.env, c.args...); code != exitRefused || !strings.Contains(said, c.say) {
			t.Errorf("%s: code %d, %q", name, code, said)
		}
	}
	jobs, err := store.List()
	if err != nil || len(jobs) != 1 || jobs[0].Request.ID != theirs.Request.ID {
		t.Fatalf("a refused command left a job: %+v %v", jobs, err)
	}
}
