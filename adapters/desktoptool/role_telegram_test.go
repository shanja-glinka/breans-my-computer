package desktoptool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
)

// The Desktop Agent refuses any action on Telegram: the agent reaches Telegram only through the core MTProto tools (IMPL-084 Assignment).
func TestTelegramIsNotReachedThroughTheDesktopAgent(t *testing.T) {
	for _, bundle := range []string{"com.tdesktop.Telegram", "ru.keepcoder.Telegram", "org.telegram.desktop", "Org.Example.TELEGRAM.helper"} {
		if !telegramBundle(bundle) {
			t.Fatalf("bundle %s was not taken for Telegram", bundle)
		}
	}
	if telegramBundle("com.apple.mail") {
		t.Fatal("mail was taken for Telegram")
	}
	for _, link := range []string{"tg://resolve?domain=example", "TG://msg", "https://t.me/example", "https://telegram.me/example"} {
		if !telegramLink(link) {
			t.Fatalf("link %s was not taken for Telegram", link)
		}
	}
	if telegramLink("https://example.com/telegram") || telegramLink("https://mail.example.com/") {
		t.Fatal("an ordinary link was taken for Telegram")
	}
	if !telegramName("Telegram") || !telegramName("telegram Desktop") || telegramName("Mail") {
		t.Fatal("application names were not classified")
	}
}

// A window whose application is Telegram is refused as the target of a role click, before the click runs.
func TestTelegramWindowIsRefusedAsARoleTarget(t *testing.T) {
	apps := json.RawMessage(`{"apps":[{"pid":7,"name":"Telegram","bundle_id":"com.tdesktop.Telegram"},{"pid":8,"name":"Mail","bundle_id":"com.apple.mail"}]}`)
	observe := func(_ context.Context, args ...string) (json.RawMessage, error) {
		if len(args) == 1 && args[0] == "list-apps" {
			return apps, nil
		}
		return nil, errors.New("unexpected observation " + args[0])
	}
	if _, _, err := roleClickApplication(t.Context(), observe, 7); !errors.Is(err, ErrTelegramViaCoreTools) {
		t.Fatalf("the Telegram window was not refused: %v", err)
	}
	if bundle, _, err := roleClickApplication(t.Context(), observe, 8); err != nil || bundle != "com.apple.mail" {
		t.Fatalf("mail was refused: %q %v", bundle, err)
	}
}

// Activation by name and links that open Telegram are refused before any program starts; the binary path is never run.
func TestTelegramActionsAreRefusedBeforeTheyRun(t *testing.T) {
	for _, args := range [][]string{
		{"activate-app", "Telegram"},
		{"launch", "Telegram"},
		{"open-url", "tg://resolve?domain=example"},
		{"open-url", "https://t.me/example"},
	} {
		if err := RunRole(t.Context(), "/nonexistent/agent-desktop", args, nil, nil, io.Discard, io.Discard); !errors.Is(err, ErrTelegramViaCoreTools) {
			t.Fatalf("%v was not refused as Telegram: %v", args, err)
		}
	}
}

// telegramWindows and roleApplications are the two observations that place a window in its owner's application: the window inventory
// and the application list.
const telegramWindows = `{"windows":[{"id":"w-7","title":"Chat with Andrea","pid":7,"accessible":true},{"id":"w-8","title":"Inbox","pid":8,"accessible":true},{"id":"w-9","title":"Secret","pid":9,"accessible":true}]}`

const roleApplications = `{"apps":[{"pid":7,"name":"Telegram","bundle_id":"com.tdesktop.Telegram"},{"pid":8,"name":"Mail","bundle_id":"com.apple.mail"}]}`

// windowObservation answers the window inventory and the application list, and fails any other observation.
func windowObservation(windows, apps string) roleDesktopObservation {
	return func(_ context.Context, args ...string) (json.RawMessage, error) {
		if len(args) == 1 && args[0] == "list-windows" {
			return json.RawMessage(windows), nil
		}
		if len(args) == 1 && args[0] == "list-apps" {
			return json.RawMessage(apps), nil
		}
		return nil, errors.New("unexpected observation")
	}
}

// failingObservation fails every observation, as an agent-desktop that cannot answer does.
func failingObservation(_ context.Context, _ ...string) (json.RawMessage, error) {
	return nil, errors.New("agent-desktop unavailable")
}

// A window is refused when its owner is Telegram and admitted when its owner is Mail; the owner comes from the fresh inventory.
func TestTelegramWindowOwnerIsRefusedAndMailAdmitted(t *testing.T) {
	observe := windowObservation(telegramWindows, roleApplications)
	if err := refuseTelegramWindow(t.Context(), "w-7", observe); !errors.Is(err, ErrTelegramViaCoreTools) {
		t.Fatalf("the Telegram window was not refused: %v", err)
	}
	if err := refuseTelegramWindow(t.Context(), "w-8", observe); err != nil {
		t.Fatalf("the Mail window was refused: %v", err)
	}
}

// A window whose owner cannot be proven is refused as window_owner_unknown: no such window, an owner the list does not name, a window
// listed twice, and a failed inventory or application list.
func TestUnprovenWindowOwnerIsRefusedAsUnknown(t *testing.T) {
	duplicated := windowObservation(`{"windows":[{"id":"w-7","title":"a","pid":7,"accessible":true},{"id":"w-7","title":"b","pid":8,"accessible":true}]}`, roleApplications)
	inventoryOnly := func(_ context.Context, args ...string) (json.RawMessage, error) {
		if len(args) == 1 && args[0] == "list-windows" {
			return json.RawMessage(telegramWindows), nil
		}
		return nil, errors.New("list-apps unavailable")
	}
	cases := []struct {
		name, window string
		observe      roleDesktopObservation
	}{
		{"no such window", "w-404", windowObservation(telegramWindows, roleApplications)},
		{"owner not listed", "w-9", windowObservation(telegramWindows, roleApplications)},
		{"window listed twice", "w-7", duplicated},
		{"inventory fails", "w-7", failingObservation},
		{"application list fails", "w-8", inventoryOnly},
	}
	for _, tc := range cases {
		if err := refuseTelegramWindow(t.Context(), tc.window, tc.observe); !errors.Is(err, ErrWindowOwnerUnknown) {
			t.Fatalf("%s: got %v, want window_owner_unknown", tc.name, err)
		}
	}
}

// The window list keeps every window and its ID, but a Telegram title reads "Telegram" and a title whose owner cannot be proven reads
// empty; an answer that is not a successful listing passes unchanged.
func TestListWindowsRedactsTitles(t *testing.T) {
	observe := windowObservation(telegramWindows, roleApplications)
	listing := []byte(`{"ok":true,"command":"list-windows","data":{"windows":[{"id":"w-7","title":"Chat with Andrea","pid":7,"accessible":true},{"id":"w-8","title":"Inbox","pid":8,"accessible":true},{"id":"w-9","title":"Secret","pid":9,"accessible":true}]}}`)
	out, err := redactRoleWindows(t.Context(), observe, listing)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Data struct {
			Windows []axWindow `json:"windows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, w := range reply.Data.Windows {
		titles[w.ID] = w.Title
	}
	if len(titles) != 3 || titles["w-7"] != "Telegram" || titles["w-8"] != "Inbox" || titles["w-9"] != "" {
		t.Fatalf("the titles were not redacted: %v", titles)
	}
	failed := []byte(`{"ok":false,"command":"list-windows","error":{"code":"PERMISSION_DENIED"}}`)
	if out, err := redactRoleWindows(t.Context(), observe, failed); err != nil || string(out) != string(failed) {
		t.Fatalf("a failed answer changed: %s %v", out, err)
	}
	if _, err := redactRoleWindows(t.Context(), observe, []byte(`{"ok":true,"command":"list-windows","data":null}`)); !errors.Is(err, ErrWindowOwnerUnknown) {
		t.Fatalf("a listing of unknown shape was not refused: %v", err)
	}
	if _, err := redactRoleWindows(t.Context(), failingObservation, listing); !errors.Is(err, ErrWindowOwnerUnknown) {
		t.Fatalf("a listing without its applications was not refused: %v", err)
	}
}

// An element that cannot be read is refused as window_owner_unknown, and an element of Telegram as Telegram.
func TestRefuseTelegramRefFailsClosed(t *testing.T) {
	if err := refuseTelegramRef(t.Context(), "@tg:e1", failingObservation); !errors.Is(err, ErrWindowOwnerUnknown) {
		t.Fatalf("an unreadable element was not refused as unknown: %v", err)
	}
	telegramElement := func(_ context.Context, args ...string) (json.RawMessage, error) {
		switch args[0] {
		case "snapshot":
			return json.Marshal(roleDesktopSnapshot{App: "Telegram", Window: axWindow{ID: "w-7", Title: "Chat", PID: 7}})
		case "list-apps":
			return json.RawMessage(roleApplications), nil
		}
		return nil, errors.New("unexpected observation")
	}
	if err := refuseTelegramRef(t.Context(), "@tg:e1", telegramElement); !errors.Is(err, ErrTelegramViaCoreTools) {
		t.Fatalf("the Telegram element was not refused: %v", err)
	}
}

// focus-window and restore name their target: without an application or a window they are refused, and an application named Telegram
// is refused before any program runs.
func TestFocusAndRestoreNeedAProvenTarget(t *testing.T) {
	cases := []struct {
		args []string
		want error
	}{
		{[]string{"focus-window"}, ErrWindowOwnerUnknown},
		{[]string{"restore"}, ErrWindowOwnerUnknown},
		{[]string{"focus-window", "--app", "Telegram"}, ErrTelegramViaCoreTools},
		{[]string{"snapshot", "--app", "Telegram"}, ErrTelegramViaCoreTools},
		{[]string{"status", "--app=Telegram"}, ErrTelegramViaCoreTools},
	}
	for _, tc := range cases {
		if err := RunRole(t.Context(), "/nonexistent/agent-desktop", tc.args, nil, nil, io.Discard, io.Discard); !errors.Is(err, tc.want) {
			t.Fatalf("%v: got %v, want %v", tc.args, err, tc.want)
		}
	}
}

// frontmostObservation is the fake frontmost provider: an untargeted snapshot answers with the application given in front, the window
// inventory and the application list place its window, and any other observation fails.
func frontmostObservation(front string) roleDesktopObservation {
	return func(_ context.Context, args ...string) (json.RawMessage, error) {
		switch {
		case len(args) >= 1 && args[0] == "snapshot":
			return json.RawMessage(front), nil
		case len(args) == 3 && args[0] == "list-windows" && args[1] == "--app":
			return json.RawMessage(telegramWindows), nil
		case len(args) == 1 && args[0] == "list-apps":
			return json.RawMessage(roleApplications), nil
		}
		return nil, errors.New("unexpected observation " + args[0])
	}
}

// An untargeted command is refused while Telegram is in front, whether it is named Telegram or only carries the Telegram bundle; Mail in
// front is admitted; a front application that cannot be placed, or cannot be observed, is refused as window_owner_unknown.
func TestUntargetedCommandIsRefusedWhileTelegramIsInFront(t *testing.T) {
	telegramByName := `{"app":"Telegram","window":{"id":"w-7","title":"Chat with Andrea"}}`
	telegramByBundle := `{"app":"Телеграм","window":{"id":"w-7","title":"Chat with Andrea"}}`
	mail := `{"app":"Mail","window":{"id":"w-8","title":"Inbox"}}`
	untargeted := [][]string{{"snapshot"}, {"find", "Send"}, {"get", "--property", "value"}, {"press", "return"}, {"mouse-click", "--xy", "10,10"}, {"clear"}, {"wait", "500"}}
	for _, args := range untargeted {
		if err := refuseRoleTargets(t.Context(), args, frontmostObservation(telegramByName)); !errors.Is(err, ErrTelegramViaCoreTools) {
			t.Fatalf("%v with Telegram in front: got %v", args, err)
		}
		if err := refuseRoleTargets(t.Context(), args, frontmostObservation(telegramByBundle)); !errors.Is(err, ErrTelegramViaCoreTools) {
			t.Fatalf("%v with the Telegram bundle in front: got %v", args, err)
		}
		if err := refuseRoleTargets(t.Context(), args, frontmostObservation(mail)); err != nil {
			t.Fatalf("%v with Mail in front was refused: %v", args, err)
		}
		if err := refuseRoleTargets(t.Context(), args, failingObservation); !errors.Is(err, ErrWindowOwnerUnknown) {
			t.Fatalf("%v with the front unobservable: got %v", args, err)
		}
	}
	unplaced := map[string]string{
		"identity unproven":     `{"app":"Mail","identity_unproven":true,"window":{"id":"w-8","title":"Inbox"}}`,
		"owner not in the list": `{"app":"Mail","window":{"id":"w-9","title":"Secret"}}`,
		"no application named":  `{"app":"","window":{"id":"w-8","title":"Inbox"}}`,
	}
	for name, front := range unplaced {
		if err := refuseRoleTargets(t.Context(), []string{"snapshot"}, frontmostObservation(front)); !errors.Is(err, ErrWindowOwnerUnknown) {
			t.Fatalf("%s: got %v, want window_owner_unknown", name, err)
		}
	}
}

// A command that names its target is checked against that target and not against the application in front: an application named by
// --app is admitted without any observation, and an element named by --root is checked as its own window.
func TestNamedTargetIsCheckedInsteadOfTheFront(t *testing.T) {
	for _, args := range [][]string{{"snapshot", "--app", "Mail"}, {"press", "return", "--app", "Mail"}} {
		if err := refuseRoleTargets(t.Context(), args, failingObservation); err != nil {
			t.Fatalf("%v was refused without an observation: %v", args, err)
		}
	}
	if err := refuseRoleTargets(t.Context(), []string{"snapshot", "--root", "@s1:e4"}, frontmostObservation(`{"app":"Mail","window":{"id":"w-8","title":"Inbox"}}`)); err != nil {
		t.Fatalf("a Mail element was refused: %v", err)
	}
	telegramElement := frontmostObservation(`{"app":"Telegram","window":{"id":"w-7","title":"Chat with Andrea"}}`)
	if err := refuseRoleTargets(t.Context(), []string{"snapshot", "--root", "@tg:e1"}, telegramElement); !errors.Is(err, ErrTelegramViaCoreTools) {
		t.Fatalf("a Telegram element was not refused: %v", err)
	}
	for _, root := range []string{"x", "--app"} {
		if err := refuseRoleTargets(t.Context(), []string{"snapshot", "--root", root}, failingObservation); !errors.Is(err, ErrWindowOwnerUnknown) {
			t.Fatalf("--root %q was not refused as unknown: %v", root, err)
		}
	}
}

// Only the commands that run against the application in front, without a named application, window, root or element, are untargeted.
func TestRoleActsOnFrontmostNamesOnlyUntargetedCommands(t *testing.T) {
	for _, args := range [][]string{{"snapshot"}, {"find", "Send"}, {"get", "--property", "value"}, {"press", "return"}, {"click"}, {"mouse-click", "--xy", "1,1", "--headed"}} {
		if !roleActsOnFrontmost(args) {
			t.Fatalf("%v runs against the application in front but was not taken as untargeted", args)
		}
	}
	for _, args := range [][]string{{"snapshot", "--app", "Mail"}, {"snapshot", "--app=Mail"}, {"find", "--window-id", "w-8", "Send"}, {"snapshot", "--root", "@s1:e1"}, {"get", "@s1:e1", "--property", "value"}, {"type", "@s1:e1", "text"}, {"list-apps"}, {"status"}, {"launch", "Mail"}, {"clipboard-set", "x"}, {"open-url", "https://example.com"}, {"focus-window", "--app", "Mail"}} {
		if roleActsOnFrontmost(args) {
			t.Fatalf("%v was taken as untargeted", args)
		}
	}
}

// A front application whose window cannot be placed is placed by its name: a name that matches one running application with a bundle is
// admitted, a name that matches Telegram by bundle is refused, and an ambiguous name is refused as window_owner_unknown.
func TestFrontApplicationWithoutAPlacedWindowIsPlacedByName(t *testing.T) {
	observation := func(front, apps string) roleDesktopObservation {
		return func(_ context.Context, args ...string) (json.RawMessage, error) {
			switch args[0] {
			case "snapshot":
				return json.RawMessage(front), nil
			case "list-apps":
				return json.RawMessage(apps), nil
			}
			return nil, errors.New("unexpected observation " + args[0])
		}
	}
	finder := `{"app":"Finder","window":{"id":"","title":""}}`
	listed := `{"apps":[{"pid":30,"name":"Finder","bundle_id":"com.apple.finder"},{"pid":7,"name":"Telegram","bundle_id":"com.tdesktop.Telegram"}]}`
	if err := refuseRoleTargets(t.Context(), []string{"press", "return"}, observation(finder, listed)); err != nil {
		t.Fatalf("Finder in front was refused: %v", err)
	}
	ambiguous := `{"apps":[{"pid":30,"name":"Finder","bundle_id":"com.apple.finder"},{"pid":31,"name":"finder","bundle_id":"com.example.finder"}]}`
	if err := refuseRoleTargets(t.Context(), []string{"press", "return"}, observation(finder, ambiguous)); !errors.Is(err, ErrWindowOwnerUnknown) {
		t.Fatalf("an ambiguous name was not refused as unknown: %v", err)
	}
	renamed := `{"apps":[{"pid":7,"name":"Mail","bundle_id":"ru.keepcoder.Telegram"}]}`
	if err := refuseRoleTargets(t.Context(), []string{"press", "return"}, observation(`{"app":"Mail","window":{"id":""}}`, renamed)); !errors.Is(err, ErrTelegramViaCoreTools) {
		t.Fatalf("Telegram under another name was not refused: %v", err)
	}
}
