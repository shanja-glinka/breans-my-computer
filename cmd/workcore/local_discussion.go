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
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contract"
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

func discussionCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs, data := newFlags("discussion", stderr)
	path := fs.String("credential-file", "", "private Discussion credential file")
	memberPath := fs.String("member-credential-file", "", "new member's private file for grant")
	inputPath := fs.String("input-file", "", "JSON action file")
	id := fs.String("request-id", "", "stable action id")
	claim := fs.Bool("claim-turn", false, "claim this agent's next turn with its history")
	var reply discussionReply
	fs.StringVar(&reply.task, "reply-to", "", "claimed task id to answer with text from stdin")
	fs.StringVar(&reply.claim, "claim-id", "", "claim id from that task")
	fs.StringVar(&reply.stance, "stance", "", "supports, objects, supports_conditionally or insufficient_data")
	fs.StringVar(&reply.kind, "statement-type", "", "fact, hypothesis, forecast or preference")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *path == "" || !localdiscussion.ValidID(*id) {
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
	var call localdiscussionv1.Call
	switch {
	case *claim && *inputPath == "" && *memberPath == "" && reply == (discussionReply{}):
		call.Action = "claim_turn"
	case !*claim && *inputPath == "" && *memberPath == "" && reply.task != "":
		call, err = reply.action(stdin)
	case !*claim && *inputPath != "" && reply == (discussionReply{}):
		call, err = readDiscussionAction(*inputPath)
	default:
		say(stderr, "choose one of --input-file, --claim-turn or --reply-to with its reply options\n")
		return exitUsage
	}
	if err != nil {
		say(stderr, "%v\n", err)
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

func readDiscussionAction(path string) (localdiscussionv1.Call, error) {
	input, err := os.Open(filepath.Clean(path))
	if err != nil {
		return localdiscussionv1.Call{}, errors.New("cannot open Discussion action")
	}
	defer func() { _ = input.Close() }()
	var call localdiscussionv1.Call
	dec := json.NewDecoder(io.LimitReader(input, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&call); err != nil || call.MemberKey != "" {
		return localdiscussionv1.Call{}, errors.New("invalid Discussion action")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return localdiscussionv1.Call{}, errors.New("expected a single Discussion action")
	}
	return call, nil
}

type discussionReply struct {
	task, claim, stance, kind string
}

// A short reply publishes the same text as its thesis. The caller supplies
// both classifications. Never infer agreement from the presence of text.
func (r discussionReply) action(stdin io.Reader) (localdiscussionv1.Call, error) {
	var call localdiscussionv1.Call
	if !localdiscussion.ValidID(r.task) || !localdiscussion.ValidID(r.claim) {
		return call, errors.New("use the task id and claim id from --claim-turn")
	}
	stance, err := contract.ParseStance(r.stance)
	if err != nil || stance == contract.StanceNotEvaluated {
		return call, errors.New("a public reply requires an evaluated --stance")
	}
	kind, err := contract.ParseStatementType(r.kind)
	if err != nil {
		return call, errors.New("specify --statement-type fact, hypothesis, forecast or preference")
	}
	const maxBytes = contract.MaxReplyLength*utf8.UTFMax + 2 // allow a final CRLF
	raw, err := io.ReadAll(io.LimitReader(stdin, maxBytes+1))
	if err != nil || len(raw) > maxBytes || !utf8.Valid(raw) {
		return call, errors.New("expected a short UTF-8 reply on stdin")
	}
	text := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	result, err := json.Marshal(contract.Result{
		PublicReply: &contract.PublicReply{Text: text, Sources: []string{}},
		Position:    contract.Position{Stance: stance, StatementType: kind, Thesis: text},
	})
	if err != nil {
		return call, err
	}
	// Reject invalid text locally so a typo does not consume an attempt.
	if _, err := contract.Parse(result); err != nil {
		return call, err
	}
	return localdiscussionv1.Call{Action: "complete_turn", TaskID: r.task, ClaimID: r.claim, Result: result}, nil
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
