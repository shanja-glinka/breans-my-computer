package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
)

func makeDiscussionCredential(args []string, stderr io.Writer) int {
	fs, _ := newFlags("discussion-credential", stderr)
	room := fs.String("discussion", "", "private Discussion id")
	actor := fs.String("actor", "", "member id")
	path := fs.String("credential-file", "", "new private credential file")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || !localdiscussion.ValidID(*room) || !localdiscussion.ValidID(*actor) || *path == "" {
		return exitUsage
	}
	var secret [32]byte
	rand.Read(secret[:])
	credential := localdiscussionv1.Credential{DiscussionID: *room, ActorID: *actor, Secret: hex.EncodeToString(secret[:])}
	file, err := os.OpenFile(filepath.Clean(*path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		say(stderr, "discussion credential could not be created\n")
		return exitFailure
	}
	err = json.NewEncoder(file).Encode(credential) //nolint:gosec // the owner deliberately creates a private credential file
	if err == nil {
		err = file.Sync()
	}
	if errors.Join(err, file.Close()) != nil {
		say(stderr, "discussion credential could not be written\n")
		return exitFailure
	}
	return exitOK
}

func readDiscussionCredential(path string) (out localdiscussionv1.Credential, err error) {
	const maxBytes = 1024
	file, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return out, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > maxBytes {
		return out, errors.New("discussion credential must be a private regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(raw) > maxBytes || json.Unmarshal(raw, &out) != nil ||
		!localdiscussion.ValidID(out.DiscussionID) || !localdiscussion.ValidID(out.ActorID) {
		return localdiscussionv1.Credential{}, errors.New("invalid discussion credential file")
	}
	if _, ok := localdiscussion.SecretDigest(out.Secret); !ok {
		return localdiscussionv1.Credential{}, errors.New("invalid discussion credential file")
	}
	return out, nil
}

func discussionCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("discussion", stderr)
	path := fs.String("credential-file", "", "private Discussion credential file")
	memberPath := fs.String("member-credential-file", "", "new member's private file for grant")
	inputPath := fs.String("input-file", "", "JSON action file")
	id := fs.String("request-id", "", "stable action id")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *path == "" || *inputPath == "" || !localdiscussion.ValidID(*id) {
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		return exitUsage
	}
	cred, err := readDiscussionCredential(*path)
	if err != nil {
		say(stderr, "invalid Discussion credential\n")
		return exitUsage
	}
	input, err := os.Open(filepath.Clean(*inputPath))
	if err != nil {
		return exitUsage
	}
	defer func() { _ = input.Close() }()
	var call localdiscussionv1.Call
	dec := json.NewDecoder(io.LimitReader(input, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&call); err != nil || call.MemberKey != "" {
		say(stderr, "invalid Discussion action\n")
		return exitUsage
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return exitUsage
	}
	if call.Action == "grant" {
		member, err := readDiscussionCredential(*memberPath)
		if err != nil || member.DiscussionID != cred.DiscussionID || member.ActorID != call.MemberID {
			say(stderr, "member credential does not match the grant\n")
			return exitUsage
		}
		call.MemberKey = member.Secret
	}
	payload, err := json.Marshal(localdiscussionv1.Input{DiscussionID: cred.DiscussionID, Secret: cred.Secret, Call: call}) //nolint:gosec // authenticated request to the owner-only Unix socket
	if err != nil {
		return exitUsage
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: localdiscussionv1.Op, Actor: cred.ActorID, CommandID: *id, Payload: payload}, stdout, stderr)
}

func serveDiscussionMCP(ctx context.Context, args []string, stderr io.Writer) int {
	fs, data := newFlags("discussion-mcp", stderr)
	path := fs.String("credential-file", "", "private Discussion credential file")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *path == "" {
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		return exitUsage
	}
	cred, err := readDiscussionCredential(*path)
	if err != nil {
		say(stderr, "invalid Discussion credential\n")
		return exitUsage
	}
	srv := workmcp.NewLocalDiscussion(clientOf(cfg), cred)
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		say(stderr, "Discussion MCP transport failed\n")
		return exitFailure
	}
	return exitOK
}
