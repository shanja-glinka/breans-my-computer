package hostworker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// Bounds of the host's MCP definition file and of the tool listing.
const (
	maxMCPServers    = 8
	maxMCPArgs       = 32
	maxMCPEnv        = 16
	maxMCPPages      = 20
	maxMCPLineBytes  = 4 << 20
	mcpListTimeout   = 30 * time.Second
	mcpProtocolLabel = "2025-06-18"
)

var (
	mcpNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	mcpEnvPattern  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
)

// mcpFile is the host's own definition file of the MCP servers a Work role may be granted (D-113 item 4). It lives in a directory
// the CLI cannot read; the owner writes it, a role never does.
type mcpFile struct {
	Servers []struct {
		Name    string   `json:"name"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
		// Env names variables of the host's own environment; their values are copied at load, never written to the file.
		Env []string `json:"env"`
	} `json:"servers"`
}

// LoadWorkMCP reads the definition file at path and returns the servers it defines. A missing file defines none. The file is
// strict: unknown fields, a relative command, a bad name or an unset environment variable refuse it whole, so a doubtful
// definition is never half-applied. getenv supplies the values of the named variables.
func LoadWorkMCP(path string, getenv func(string) (string, bool)) ([]orch.WorkMCP, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the host's own configuration file
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("work MCP definitions unreadable: %w", err)
	}
	var file mcpFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil || len(file.Servers) > maxMCPServers {
		return nil, errors.New("work MCP definitions invalid")
	}
	var out []orch.WorkMCP
	seen := map[string]bool{}
	for _, s := range file.Servers {
		if !mcpNamePattern.MatchString(s.Name) || seen[s.Name] || !filepath.IsAbs(s.Command) || filepath.Clean(s.Command) != s.Command ||
			len(s.Args) > maxMCPArgs || len(s.Env) > maxMCPEnv {
			return nil, errors.New("work MCP definitions invalid")
		}
		seen[s.Name] = true
		def := orch.WorkMCP{Name: s.Name, Command: s.Command, Args: append([]string{}, s.Args...)}
		for _, name := range s.Env {
			value, ok := getenv(name)
			if !mcpEnvPattern.MatchString(name) || !ok {
				return nil, errors.New("work MCP definitions invalid")
			}
			def.Env = append(def.Env, name+"="+value)
		}
		out = append(out, def)
	}
	return out, nil
}

// ListWorkMCPTools starts the server of the definition and lists its real tools over stdio (initialize, tools/list), then stops
// it. The server runs with the definition's environment and a minimal PATH only. It is the host's own, owner-installed program;
// it is started by the host, outside any CLI sandbox, once at start. No tool is called.
func ListWorkMCPTools(ctx context.Context, server orch.WorkMCP) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, mcpListTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, server.Command, server.Args...) //nolint:gosec // the owner's own definition, validated at load
	cmd.Env = append([]string{"PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin"}, server.Env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp server did not start: %w", err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	reader := bufio.NewReaderSize(stdout, 64<<10)
	call := func(id int, method string, params any) (json.RawMessage, error) {
		req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := stdin.Write(append(req, '\n')); err != nil {
			return nil, err
		}
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil && len(line) == 0 {
				return nil, fmt.Errorf("mcp server closed: %w", err)
			}
			if len(line) > maxMCPLineBytes {
				return nil, errors.New("mcp answer too large")
			}
			var msg struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &msg) != nil || msg.ID == nil || *msg.ID != id {
				continue // a notification or a log line of the server
			}
			if len(msg.Error) > 0 && string(msg.Error) != "null" {
				return nil, errors.New("mcp server refused " + method)
			}
			return msg.Result, nil
		}
	}
	if _, err := call(1, "initialize", map[string]any{"protocolVersion": mcpProtocolLabel, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "breans-host", "version": "1"}}); err != nil {
		return nil, err
	}
	note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if _, err := io.WriteString(stdin, string(note)+"\n"); err != nil {
		return nil, err
	}
	var tools []string
	cursor := ""
	for page := range maxMCPPages {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := call(2+page, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if json.Unmarshal(raw, &res) != nil {
			return nil, errors.New("mcp tool list invalid")
		}
		for _, t := range res.Tools {
			tools = append(tools, t.Name)
		}
		if res.NextCursor == "" {
			return tools, nil
		}
		cursor = res.NextCursor
	}
	return nil, errors.New("mcp tool list too long")
}
