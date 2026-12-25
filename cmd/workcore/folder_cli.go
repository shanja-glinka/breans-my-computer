package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
)

// folderCommand runs `workcore folder set|show`: the owner chooses, or reads, the work folder of a work id on this
// computer. A work built from an assembly revision whose role reads or writes files is created only when its folder
// was chosen here first (IMPL-067 B5, R3-5b); the folder cannot be set from the web, and its path never leaves the
// computer.
func folderCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "set" && args[0] != "show") {
		say(stderr, "usage: workcore folder set --work W --path P --mode read|write\n       workcore folder show --work W\n")
		return exitUsage
	}
	name := "folder " + args[0]
	fs, data := newFlags(name, stderr)
	workID := fs.String("work", "", "work id")
	path := fs.String("path", "", "the work folder on this computer, with set")
	mode := fs.String("mode", "", "read or write, with set")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	if *workID == "" || (args[0] == "set" && (*path == "" || *mode == "")) {
		say(stderr, "workcore %s: --work is needed, and --path and --mode with set\n", name)
		return exitUsage
	}
	if args[0] == "set" && *mode != workbridgev1.WorkspaceRead && *mode != workbridgev1.WorkspaceWrite {
		say(stderr, "workcore %s: --mode is read or write\n", name)
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore %s: %v\n", name, err)
		return exitUsage
	}
	return sendFolder(ctx, cfg, args[0], *workID, *path, *mode, stdout, stderr)
}

// sendFolder sends the folder request to the running work core and prints its answer as JSON.
func sendFolder(ctx context.Context, cfg config.WorkCoreConfig, verb, workID, path, mode string, stdout, stderr io.Writer) int {
	client := clientOf(cfg)
	var (
		got workapi.FolderAnswer
		err error
	)
	if verb == "set" {
		got, err = client.SetFolder(ctx, workID, path, mode)
	} else {
		got, err = client.ShowFolder(ctx, workID)
	}
	if err != nil {
		if remote, ok := errors.AsType[*workapi.RemoteError](err); ok {
			say(stderr, "workcore folder %s: %s\n", verb, remote.Error())
			return exitRefused
		}
		say(stderr, "workcore folder %s: %v\n", verb, err)
		return exitUnreachable
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(got)
	return exitOK
}
