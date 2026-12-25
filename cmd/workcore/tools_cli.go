package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
)

// toolsCommand runs `workcore tools list|allow|refuse`: the owner sees the tools written for the roles of the works of this
// computer and decides, here, whether the exact command is refused (IMPL-070 B5a, D-129 item 3, D-137). The decision is made on the
// computer and nowhere else: the site has no way to this socket.
func toolsCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != workapi.ToolsList && args[0] != workapi.ToolsAllow && args[0] != workapi.ToolsRefuse) {
		say(stderr, "usage: workcore tools list [--work W]\n       workcore tools allow DIGEST\n       workcore tools refuse DIGEST\n")
		return exitUsage
	}
	verb := args[0]
	fs, data := newFlags("tools "+verb, stderr)
	workID := fs.String("work", "", "narrow the list to one work, with list")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	rest := fs.Args()
	if (verb == workapi.ToolsList && (len(rest) != 0)) || (verb != workapi.ToolsList && (len(rest) != 1 || *workID != "")) {
		say(stderr, "workcore tools %s: list takes no argument; allow and refuse take one fingerprint\n", verb)
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore tools %s: %v\n", verb, err)
		return exitUsage
	}
	client := clientOf(cfg)
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if verb == workapi.ToolsList {
		rows, err := client.Tools(ctx, *workID)
		if err != nil {
			return toolsFailure(verb, err, stderr)
		}
		_ = enc.Encode(struct {
			Tools []workapi.ToolRow `json:"tools"`
		}{rows})
		return exitOK
	}
	digest, err := client.DecideTool(ctx, rest[0], verb == workapi.ToolsAllow)
	if err != nil {
		return toolsFailure(verb, err, stderr)
	}
	_ = enc.Encode(struct {
		Digest   string `json:"digest"`
		Decision string `json:"decision"`
	}{digest, map[bool]string{true: "allowed", false: "refused"}[verb == workapi.ToolsAllow]})
	return exitOK
}

func toolsFailure(verb string, err error, stderr io.Writer) int {
	if remote, ok := errors.AsType[*workapi.RemoteError](err); ok {
		say(stderr, "workcore tools %s: %s\n", verb, remote.Error())
		return exitRefused
	}
	say(stderr, "workcore tools %s: %v\n", verb, err)
	return exitUnreachable
}
