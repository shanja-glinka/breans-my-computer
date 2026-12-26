//go:build cliproof

package codexappserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// TestLocalSkillsCodexInstalledCLI checks linked roots and implicit discovery without a login or a model turn.
func TestLocalSkillsCodexInstalledCLI(t *testing.T) {
	home, private, visible := t.TempDir(), t.TempDir(), t.TempDir()
	add := func(base, name string) string {
		t.Helper()
		dir := filepath.Join(home, base, "skills", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + name + "\ndescription: Check visibility of a local skill.\n---\nSample.\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	add(".agents", "breans-disabled")
	source := add(".claude", "breans-visible")
	if err := os.Symlink(source, filepath.Join(visible, "123456789012345678901234")); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	args := []string{"app-server"}
	for _, setting := range codexcli.AppServerHandsSettings(home) {
		args = append(args, "-c", setting)
	}
	cmd := exec.CommandContext(ctx, "codex", args...)
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + private, "CODEX_HOME=" + private, "TMPDIR=" + private, "SHELL=/bin/sh"}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = input.Close()
		stop()
		_ = cmd.Wait()
	}()
	enc, dec := json.NewEncoder(input), json.NewDecoder(output)
	call := func(id int, method string, params any) json.RawMessage {
		t.Helper()
		req := map[string]any{"method": method, "params": params}
		if id != 0 {
			req["id"] = id
		}
		if err := enc.Encode(req); err != nil {
			t.Fatal(err)
		}
		for id != 0 {
			var reply struct {
				ID     int
				Result json.RawMessage
				Error  *struct{ Code int }
			}
			if err := dec.Decode(&reply); err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			if reply.ID == id {
				if reply.Error != nil {
					t.Fatalf("%s: error %d", method, reply.Error.Code)
				}
				return reply.Result
			}
		}
		return nil
	}
	call(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "Breans", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": true}})
	call(0, "initialized", map[string]any{})
	id := 1
	rpc := func(_ context.Context, method string, params, out any) error {
		id++
		raw := call(id, method, params)
		if out == nil {
			return nil
		}
		return json.Unmarshal(raw, out)
	}
	if err := configureNativeSkills(ctx, rpc, home, private, []string{visible}); err != nil {
		t.Fatal(err)
	}
	raw := call(id+1, "skills/list", map[string]any{"cwds": []string{home}, "forceReload": true})
	var result struct {
		Data []struct {
			Skills []struct {
				Name    string
				Enabled bool
			}
		}
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range result.Data {
		for _, skill := range entry.Skills {
			if skill.Name == "breans-disabled" && skill.Enabled {
				t.Fatal("Codex discovered a disabled skill outside the projection")
			}
			if skill.Name == "breans-visible" && skill.Enabled {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("Codex did not list the linked skill")
	}
}
