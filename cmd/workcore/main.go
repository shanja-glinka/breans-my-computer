// Command workcore runs the local Work core on the owner's machine (IMPL-067 B2). The serve
// subcommand owns the data directory and its socket. The other subcommands and the mcp stdio server
// send requests to that socket; none of them opens the database.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// Exit codes of the command. A refusal is an answer of the work core that a person must act on; an
// unreachable core is exit 4, so a script can start it and retry.
const (
	exitOK          = 0
	exitFailure     = 1
	exitUsage       = 2
	exitRefused     = 3
	exitUnreachable = 4
)

const usage = `usage: workcore <command> [flags]

Commands:
  serve     own the data directory, serve its socket and schedule the works.
            --executor=none   keep local plans and materialize their ready tasks. The native agent polls and runs its tasks.
            --executor=core   also register the works and run their attempts through Core as this
                              host; needs HOST_ID, HOST_ORCH_URL, HOST_PERSONAL_KEY_ROOT and the
                              managed vault key of the host worker.
  register  register a work from a JSON file: --file work.json [--command-id ID]
            or from an assembly revision of Core: --assembly REV --work W --owner O [--workspace PATH]
            owner policy-only revision (may be queued with --executor=none):
              --work W --owner O --config-revision NEW --expect-revision OLD
              --expect-policy-digest SHA256 --cooperator-turns-per-hour N [--command-id ID]
            [--max-parallel N] [--max-attempts N] [--command-id ID]; needs the work core started with
            --executor=core. The composition, the roles and the review rounds come from Core. --workspace is
            the work folder on this computer, used when a role of the assembly reads or writes files: it must
            be a directory of yours that is not your home directory or a parent of it, not inside ~/.ssh,
            ~/Library or a directory of a CLI or of the credentials, and not the folder of another work. The
            path stays on this computer; Core is told the mode (none, read or write) only.
            select the cooperator of an existing local Work:
              --work W --owner O --local-cooperator A --expect-revision OLD --config-revision NEW [--command-id ID]
  duty      send a duty event to the duty slot of a work: --work W --event-id E --text T. The work core
            accepts it as a message of the system; the same event id is the same event, also after a restart.
  timer     schedule, inspect or cancel one local event for an existing duty role:
            timer schedule --work W --event-id E --at RFC3339 --text T
            timer list --work W; timer inspect|cancel --work W --event-id E
            active timers are capped at 16 per owner; delivery runs only with --executor=core and a duty role.
  send      accept a message as a new item or as a reply:
            --work W [--to P] --text T [--actor A] [--reply-to-question Q]
            [--message-id ID] [--item-id ID] [--command-id ID]
  stop      stop an item: --work W --item I [--actor A] [--command-id ID]
  state     print one page of the state of a work: --work W [--after CURSOR] [--limit N]
            (N 1 to 500, default 200). The page holds no texts, only their lengths; next_after
            is the --after of the next page.
  messages  print one page of the kept messages: --work W [--after CURSOR] [--limit N]
  message   print the text of one kept message: --work W --id M
  item      print the goal text of one item: --work W --id I
  question  print the text of one question: --work W --id Q
  result    print the text and the evidence of one result: --work W --execution-request R
  history   print one page of the full history of an item: --work W --item I --kind K [--after CURSOR] [--limit N]
            K is attempts, questions or dependencies (N 1 to 500, default 200). next_after is the --after of the next page.
  rebind    move a work bound to another computer to this one: --work W [--command-id ID]
            needs the work core started with --executor=core; a retry with the same --command-id
            returns the receipt of the first move. state prints the projection of the work
            (active, baseline or bound_elsewhere) with its pushed_seq.
  folder    choose or read the work folder of a work id on this computer, before the work exists:
            folder set --work W --path P --mode read|write; folder show --work W. The folder goes through the same
            check as --workspace of register. A work created from the web whose role reads or writes files is
            created only when its folder was set here first; without it the creation fails with workspace_required.
            A registered work keeps its folder (change it with register --workspace). The path stays on this computer.
  tools     the tools the role authors wrote for the roles of your works (D-129, D-137). tools list [--work W] prints each
            with its role, name, exact command, whether it changes state, its state (allowed or refused)
            and its fingerprint; tools refuse DIGEST forbids that exact command on this computer, and tools allow DIGEST
            removes the refusal (a prefix of at least 8 characters of the fingerprint will do). A tool runs without any
            permission step unless you refused its exact command here. The site cannot refuse or allow.
  demand    Yandex Wordstat through the owner's computer registry. Paid, read-only requests:
            top PHRASE REGION COUNT | trend PHRASE REGION day|week|month | regions PHRASE.
            REGION is a Yandex region ID or all. COUNT is 1 to 2000.
  doc       the program of the skill "Документы и таблицы" (D-179), in Russian: doc read|part|sheets|range|find|fields
            shows .docx, .xlsx, .pptx, .pdf, .csv/.tsv and text files as text; doc fill|from-text|from-table|change makes a
            new .docx or .xlsx and never writes over a file. A role tool runs it with the place it may use (WORKCORE_TOOL_WORK_FOLDER,
            WORKCORE_TOOL_FOLDER_MODE, WORKCORE_TOOL_TURN_DIR); in a terminal it uses the current directory. doc help lists them.
  video     the program of the video skills "Видеостудия" and "Видеомонтаж" (D-196), in Russian: video kit|inspect|look|frame
            draws a scene (a .js that returns SVG frames, run in a sandbox) or shows a film as pictures; video render|voice|sound|mix
            makes the film, the voice and the sound; video cut|join|fit|captions|probe|check edits and checks a film. The tools
            (ffmpeg, the voices) are downloaded by serve and checked by their sha256; video setup does it in a terminal. It never
            writes over a file and takes the same place as doc. video help lists them.
  meeting   the program of the skill "Встречи и конспекты" (IMPL-117), in Russian: meeting join|status|transcript|leave|save|
            transcribe|list. serve attends the meeting of a link the owner wrote and transcribes it on this computer; an agent
            reaches it only as a role tool or a skill command. meeting setup and meeting doctor are for the owner's terminal.
  project   the program of the skill "Запуск проекта" (D-223), in Russian: project prepare|run|look|wait installs the dependencies
            of the copy of a work, runs a script the project itself names and shows a page of the project in the headless browser of
            this computer. serve does the job; an agent reaches it only as a tool of its role.
  page, notify  "Действия на компьютере" (D-223): page read shows a public page and notify show displays a notice.
  file      "Файлы на компьютере" (D-240): list|read|range|find|ask accesses folders the owner allows. change prepares
            edits at the owner's request in a personal conversation. In a terminal the owner grants read access with
            file allow PATH and permits edits separately with file write NAME. See file folders|readonly NAME|forget NAME.
  works     list the registered works
  command   apply any command: --work W --op OP [--payload JSON] [--actor A] [--command-id ID]
  agent-grant  preview (same options as issue) shows the proposed scope, MCP and revoke arguments without granting access
  agent-grant  issue --work W --participant A --credential-file NEW [--recipients B,C] [--broadcast] [--read-inbox] [--read-own-profile] [--wake-recipient B] [--coordinate]
               [--create-agents N] [--create-works M] [--create-chats C] [--invite-local-agents K] [--execute-own-tasks] [--schedule-own]
               revoke --work W --participant A
  agent-plan-event  arm matching event plans as the owner: --work W --key KEY --event-id ID
  chat-plan-event  signal one scheduled Chat event: --chat C --owner O --key E --event-id ID
  chat-grant  issue --chat C --owner O --agent A --credential-file NEW [--recipients B,C] [--broadcast] [--read-history] [--request-recipient B] [--execute-own-turns] [--schedule-own]
              revoke --chat C --owner O --agent A
  discussion-credential  create a new private local Discussion credential for a thread and member
  discussion  use --credential-file and --request-id with --input-file, --claim-turn or
              --reply-to TASK --claim-id ID --stance STANCE --statement-type TYPE (text on stdin)
  discussion-mcp  serve one native Discussion participant over MCP stdio using --credential-file
  mcp       serve the work tools over MCP stdio [--agent-credential-file FILE for scoped agent tools]
  version   print the release of this build and the version of its local protocol as JSON
            ({"release":"<label>","protocol":N}); the host worker reads it before it starts serve

Every command except help takes --data DIR, which must be the work data directory itself: WORKCORE_DATA_DIR, or
~/.breans/workcore when that is unset. The host worker denies exactly that directory, so another --data is refused;
set WORKCORE_DATA_DIR instead. A command id is generated
when the flag is empty and printed to stderr before the send; pass it as --command-id to retry the same command.
The message and item ids of a send that names none derive from its command id (msg-ID, item-ID), so a retry
with the same --command-id returns the receipt of the first send.

Exit codes: 0 ok, 1 failure, 2 usage, 3 refused by the work core, 4 work core not reachable.
`

// buildRelease is the release label of this build, set by release/build.sh with -ldflags. The host worker of the
// same release compares it with its own before it starts serve beside itself (IMPL-067 B5c).
//
//nolint:gochecknoglobals // set at link time by release/build.sh (-X main.buildRelease)
var buildRelease string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run dispatches the subcommand named by args[0] and returns the exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		say(stderr, "%s", usage)
		return exitUsage
	}
	rest := args[1:]
	switch args[0] {
	case "serve":
		return serve(ctx, rest, stderr)
	case "register":
		return registerWork(ctx, rest, stdout, stderr)
	case "duty":
		return dutyEvent(ctx, rest, stdout, stderr)
	case "timer":
		return timerCommand(ctx, rest, stdout, stderr)
	case "send":
		return sendMessage(ctx, rest, stdout, stderr)
	case "stop":
		return stopItem(ctx, rest, stdout, stderr)
	case "state":
		return readState(ctx, rest, stdout, stderr)
	case "messages":
		return readMessages(ctx, rest, stdout, stderr)
	case "message":
		return readMessage(ctx, rest, stdout, stderr)
	case "item":
		return readItem(ctx, rest, stdout, stderr)
	case "question":
		return readQuestion(ctx, rest, stdout, stderr)
	case "result":
		return readResult(ctx, rest, stdout, stderr)
	case "history":
		return readHistory(ctx, rest, stdout, stderr)
	case "rebind":
		return rebindWork(ctx, rest, stdout, stderr)
	case "folder":
		return folderCommand(ctx, rest, stdout, stderr)
	case "tools":
		return toolsCommand(ctx, rest, stdout, stderr)
	case "demand":
		return demandCommand(ctx, rest, stdout, stderr)
	case "doc":
		return docCommand(ctx, rest, stdout, stderr)
	case "video":
		return videoCommand(ctx, rest, stdout, stderr)
	case "meeting":
		return meetingCommand(ctx, rest, stdout, stderr)
	case "project":
		return projectCommand(ctx, rest, stdout, stderr)
	case "page", "file", "notify", "note":
		return deskCommand(ctx, args[0], rest, stdout, stderr)
	case "works":
		return listWorks(ctx, rest, stdout, stderr)
	case "command":
		return runCommand(ctx, rest, stdout, stderr)
	case "agent-plan-event":
		return localPlanEvent(ctx, args[1:], stdout, stderr)
	case "agent-grant":
		return agentGrantCommand(ctx, rest, stdout, stderr)
	case "discussion-credential":
		return makeDiscussionCredential(rest, stderr)
	case "discussion":
		return discussionCommand(ctx, rest, os.Stdin, stdout, stderr)
	case "discussion-mcp":
		return serveDiscussionMCP(ctx, rest, stderr)
	case "chat-plan-event":
		return chatPlanEvent(ctx, rest, stdout, stderr)
	case "chat-grant":
		return chatGrantCommand(ctx, rest, stdout, stderr)
	case "mcp":
		return serveMCP(ctx, rest, stderr)
	case "version":
		return printVersion(stdout)
	case "help", "-h", "--help":
		say(stdout, "%s", usage)
		return exitOK
	}
	say(stderr, "unknown command %q\n\n%s", args[0], usage)
	return exitUsage
}

// versionAnswer is what the version command prints: the release label of the build (empty in a build without one) and
// the version of the local Work protocol (workv1.Version) that its socket speaks. cmd/hostworker reads the same fields.
type versionAnswer struct {
	Release  string `json:"release"`
	Protocol int    `json:"protocol"`
	// Features are the optional abilities of this build that its host must know before it announces them: work_files_v1 means the core
	// takes the files of a message (accept_message with files), keeps their state in its journal and lists the pending ones; work_role_image_output_v1
	// means it can return a bounded typed image from a role tool without adding the bytes to a Work receipt or journal;
	// work_tool_turn_dir_v1 means it takes the area of the turn with a call of work_tool and gives it to the tool (D-179 item 3).
	Features []string `json:"features,omitempty"`
}

// printVersion writes the version answer of this build on stdout and returns the exit code.
func printVersion(stdout io.Writer) int {
	if err := json.NewEncoder(stdout).Encode(versionAnswer{Release: buildRelease, Protocol: workv1.Version, Features: []string{
		workfilesv1.CapabilityWorkFilesV1, workbridgev1.CapabilityWorkReplyV1, workbridgev1.CapabilityWorkRoleImageOutputV1,
		workbridgev1.CapabilityWorkImageGenerationV1,
		workskillv1.FeatureNativeImageV1,
		workskillv1.FeatureToolTurnDirV1, workbridgev1.CapabilityWorkDueDutyV1, workbridgev1.CapabilityWorkNativeDutyFenceV1, workbridgev1.CapabilityWorkNativeCoordinationV1,
		workbridgev1.CapabilityWorkSourceSheetV1, workskillv1.FeatureProjectWorkspaceV1,
	}}); err != nil {
		return exitFailure
	}
	return exitOK
}

// say writes a line of command output; a failed write to a terminal is not an error the command can act on.
func say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// newFlags returns the flag set of a subcommand with the --data flag every subcommand takes.
func newFlags(name string, stderr io.Writer) (fs *flag.FlagSet, dataDir *string) {
	fs = flag.NewFlagSet("workcore "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir = fs.String("data", "", "work data directory; it must equal WORKCORE_DATA_DIR (default ~/.breans/workcore)")
	return fs, dataDir
}

// loadConfig reads the environment and returns the work core configuration for the data directory of
// config.LoadWorkCoreDataDir: WORKCORE_DATA_DIR, or the default of config.DefaultWorkCoreDataDir when it is unset. That
// is the directory the host worker denies to its turns, so the core uses no other one. A --data flag that names any
// other directory is refused before anything is opened, and the message says to set WORKCORE_DATA_DIR instead.
func loadConfig(data string) (config.WorkCoreConfig, error) {
	cfg, err := config.LoadWorkCore()
	if err != nil {
		return config.WorkCoreConfig{}, err
	}
	dir, err := config.LoadWorkCoreDataDir()
	if err != nil {
		return config.WorkCoreConfig{}, err
	}
	if data != "" && data != dir {
		return config.WorkCoreConfig{}, fmt.Errorf("--data %q is refused: the work data directory is %q, the one the host worker denies; set WORKCORE_DATA_DIR to %q and leave out --data", data, dir, data)
	}
	cfg.DataDir = dir
	return cfg, nil
}

// exitFor maps an answer of the work core to its exit code: an internal failure is 1, a refusal is 3.
func exitFor(resp workv1.Response) int {
	if resp.Error == nil {
		return exitOK
	}
	if resp.Error.Code == workv1.CodeInternal {
		return exitFailure
	}
	return exitRefused
}

// printAnswer writes the answer as indented JSON on stdout.
func printAnswer(w io.Writer, resp workv1.Response) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(resp)
}
