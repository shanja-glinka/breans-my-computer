package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// agentGrantCommand issues a new posting credential to a private file or
// revokes the named participant's grant as the local Work owner.
func agentGrantCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "preview" && args[0] != "issue" && args[0] != "revoke") {
		say(stderr, "workcore agent-grant: choose preview, issue or revoke\n")
		return exitUsage
	}
	grant := args[0] != "revoke"
	fs, data := newFlags("agent-grant "+args[0], stderr)
	workID := fs.String("work", "", "Work ID")
	participant := fs.String("participant", "", "agent participant ID")
	recipients := fs.String("recipients", "", "comma-separated allowed participant IDs")
	broadcast := fs.Bool("broadcast", false, "let the agent address all selected recipients")
	coordinate := fs.Bool("coordinate", false, "let the selected local cooperator coordinate and assign Work tasks")
	readInbox := fs.Bool("read-inbox", false, "let the agent read messages addressed to itself")
	readProfile := fs.Bool("read-own-profile", false, "allow reading this member’s own persisted local definition")
	wakeRecipient := fs.String("wake-recipient", "", "explicit recipient this agent may address with a Work inbox request")
	agentLimit := fs.Int("create-agents", 0, "total number of local agent definitions this scope may create")
	workLimit := fs.Int("create-works", 0, "total number of local Works this scope may create")
	chatLimit := fs.Int("create-chats", 0, "total local Chats this scope may create with its own definitions")
	inviteLimit := fs.Int("invite-local-agents", 0, "maximum local agent definitions this participant may invite into Works it created")
	execute := fs.Bool("execute-own-tasks", false, "let the native agent claim and complete its own local tasks")
	schedule := fs.Bool("schedule-own", false, "let the native agent plan its own local turns")
	credentialFile := fs.String("credential-file", "", "new private file for the credential")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 || *workID == "" || *participant == "" || *agentLimit < 0 || *workLimit < 0 || *chatLimit < 0 || *inviteLimit < 0 ||
		(grant && *credentialFile == "") ||
		(!grant && (*recipients != "" || *broadcast || *readInbox || *readProfile || *coordinate || *agentLimit != 0 || *workLimit != 0 || *chatLimit != 0 || *inviteLimit != 0 || *execute || *schedule || *wakeRecipient != "" || *credentialFile != "")) {
		say(stderr, "workcore agent-grant: use --work and --participant, plus --credential-file for preview or issue\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore agent-grant: %v\n", err)
		return exitUsage
	}
	client := clientOf(cfg)
	w, code := readOwnedWork(ctx, client, *workID, stderr)
	if code != exitOK {
		return code
	}
	if args[0] == "preview" {
		return previewAgentGrant(w, *participant, *credentialFile, fs, stdout, stderr)
	}
	owner := w.OwnerID
	if !grant {
		payload, err := json.Marshal(workv1.AgentPostRevokePayload{ParticipantID: *participant})
		if err != nil {
			return exitFailure
		}
		return sendRequest(ctx, client, workv1.Request{Op: workv1.OpAgentPostRevoke, WorkID: *workID, Actor: owner, Payload: payload}, stdout, stderr)
	}
	digest, err := writeAgentCredential(*credentialFile, workv1.AgentPostCredential{
		WorkID: *workID, ParticipantID: *participant, Coordinate: *coordinate, ReadOwnProfile: *readProfile, CreateAgents: *agentLimit > 0, CreateWorks: *workLimit > 0, CreateChats: *chatLimit > 0, InviteAgents: *inviteLimit > 0,
		ExecuteOwnTasks: *execute, ScheduleOwn: *schedule,
	})
	if err != nil {
		say(stderr, "workcore agent-grant: could not write a new private credential file: %v\n", err)
		return exitFailure
	}
	var recipientIDs []string
	if *recipients != "" {
		recipientIDs = strings.Split(*recipients, ",")
	}
	payload, err := json.Marshal(workv1.AgentPostGrantPayload{
		ParticipantID: *participant, Digest: digest, Recipients: recipientIDs, Broadcast: *broadcast, ReadInbox: *readInbox, ReadOwnProfile: *readProfile, Coordinate: *coordinate, WakeRecipient: *wakeRecipient,
		CreateAgents: *agentLimit, CreateWorks: *workLimit, CreateChats: *chatLimit, InviteAgents: *inviteLimit, ExecuteOwnTasks: *execute, ScheduleOwn: *schedule,
	})
	if err != nil {
		return exitFailure
	}
	code = sendRequest(ctx, client, workv1.Request{Op: workv1.OpAgentPostGrant, WorkID: *workID, Actor: owner, Payload: payload}, stdout, stderr)
	if code != exitOK {
		// If the response was lost, the credential may already be active.
		say(stderr, "workcore agent-grant: credential file retained, revoke the grant before discarding it if the outcome is unknown\n")
	}
	return code
}

// writeAgentCredential creates a file before submitting the digest, so a failed
// or unanswered output cannot leave a successfully issued secret unavailable.
func writeAgentCredential(path string, credential workv1.AgentPostCredential) (string, error) {
	var secret [32]byte
	rand.Read(secret[:])
	credential.Secret = base64.RawURLEncoding.EncodeToString(secret[:])
	file, err := os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the owner names a new file, and O_EXCL prevents replacing any existing path
	if err != nil {
		return "", err
	}
	err = json.NewEncoder(file).Encode(credential) //nolint:gosec // the secret is written only to the owner's new mode-0600 file
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	digest := sha256.Sum256(secret[:])
	return hex.EncodeToString(digest[:]), nil
}

func readAgentCredential(path string) (workv1.AgentPostCredential, error) {
	var credential workv1.AgentPostCredential
	file, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return credential, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return credential, err
	}
	const maxBytes = 1024
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > maxBytes {
		return credential, errors.New("credential must be a private regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return credential, err
	}
	if len(raw) > maxBytes || json.Unmarshal(raw, &credential) != nil ||
		(credential.WorkID == "") == (credential.ChatID == "") ||
		len(credential.WorkID) > workv1.MaxIDBytes || len(credential.ChatID) > workv1.MaxIDBytes ||
		credential.ParticipantID == "" || len(credential.ParticipantID) > workv1.MaxIDBytes {
		return workv1.AgentPostCredential{}, errors.New("invalid agent credential file")
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(credential.Secret)
	if err != nil || len(secret) != 32 {
		return workv1.AgentPostCredential{}, errors.New("invalid agent credential file")
	}
	return credential, nil
}
