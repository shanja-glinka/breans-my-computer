package desktoptool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
)

// Errors returned when a role's requested desktop command is outside the role's range or lacks verified application evidence.
var (
	ErrRoleClickUnverified = errors.New("desktop_role_click_target_unverified")
	ErrMailRoleClick       = errors.New("mail_role_navigation_unverified")
	// ErrRoleCommand refuses a command or an option the signed role wrapper does not run.
	ErrRoleCommand = errors.New("desktop_command_not_allowed")
	// ErrRoleURL refuses a link that is not an https:// or tg:// address.
	ErrRoleURL = errors.New("desktop_url_not_allowed")
	// ErrTelegramViaCoreTools refuses any action whose target is Telegram: the agent reaches Telegram only through the core MTProto tools.
	ErrTelegramViaCoreTools = errors.New("telegram_via_core_tools_only")
	// ErrWindowOwnerUnknown refuses an action on a window or element whose owning application cannot be proven: the agent acts only on
	// what it can place outside Telegram.
	ErrWindowOwnerUnknown = errors.New("window_owner_unknown")
)

type roleDesktopObservation func(context.Context, ...string) (json.RawMessage, error)

// roleCommand reports the agent-desktop commands an agent may run through the signed role wrapper (D-187 item 7): observation, input on
// a fresh element, keys, the mouse at screen coordinates with --headed, the clipboard and links. The agent chooses every step; the
// command itself is checked by agent-desktop against its snapshot and the operating system's permissions (D-155).
func roleCommand(name string) bool {
	switch name {
	case "activate-app":
		return true
	case "status", "permissions", "skills", "launch", "focus-window", "restore", "list-windows", "list-apps", "list-displays",
		"list-surfaces", "snapshot", "find", "get", "is", "click", "double-click", "right-click", "type", "set-value", "clear", "focus",
		"select", "toggle", "check", "uncheck", "expand", "collapse", "scroll", "scroll-to", "press", "hover", "mouse-click",
		"mouse-wheel", "clipboard-set", "wait", "open-url":
		return true
	}
	return false
}

var (
	roleRefusedOption = regexp.MustCompile(`^--(screenshot|trace|trace-strict|debug|cdp|force|session|agent-id)(=|$)`)
	roleLaunchOptions = regexp.MustCompile(`^\[("--activate"(,"--timeout(=|",")[0-9]{1,7}")?|"--timeout(=|",")[0-9]{1,7}"(,"--activate")?)?\]$`)
	roleURL           = regexp.MustCompile(`^(https://|tg://)[^\x00-\x20\x7f]+$`)
	// rolePrivacyPane names one pane of Privacy & Security in macOS System Settings: the agent opens it for the owner after the
	// owner agreed to grant an access the agent was refused (D-187 item 7); the owner flips the switch, the agent only shows the place.
	rolePrivacyPane   = regexp.MustCompile(`^x-apple\.systempreferences:com\.apple\.preference\.security\?Privacy_(Accessibility|Automation|ScreenCapture|AllFiles)$`)
	roleCaptureFolder = regexp.MustCompile(`^cv-[A-Za-z0-9]{6}$`)
)

// maxRoleText bounds the text an agent types or sets in one call; agent-desktop itself takes at most 10 000 bytes for type.
const maxRoleText = 10_000

// RunRole runs one desktop command of a role through the signed wrapper. It refuses commands and options outside roleCommand, keeps
// typed text out of process arguments, verifies that a clicked or edited element belongs to a proven window of a running application,
// refuses an untargeted command while the application in front is Telegram, and refuses what the role wrapper does not run.
func RunRole(ctx context.Context, bin string, args, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if roleWindowCapture(args) {
		// The signed desktop_image wrapper captures one window into its own fresh temporary folder (a separate permission). The window must first
		// be proven outside Telegram.
		if err := refuseTelegramWindow(ctx, args[2], roleObservation(bin, env)); err != nil {
			return err
		}
		return Run(ctx, bin, args, env, nil, stdout, stderr)
	}
	if len(args) == 0 || !roleCommand(args[0]) || slices.ContainsFunc(args, roleRefusedOption.MatchString) {
		return ErrRoleCommand
	}
	if err := refuseRoleTargets(ctx, args, roleObservation(bin, env)); err != nil {
		return err
	}
	if scope, protected := personalupdate.DesktopRoleScopeFrom(ctx); protected {
		return runVerifiedRole(ctx, bin, args, env, scope.ObserveOnly, stdout, stderr)
	}
	switch args[0] {
	case "open-url":
		if len(args) >= 2 && telegramLink(args[1]) {
			return ErrTelegramViaCoreTools
		}
		return openRoleURL(ctx, args, stdout)
	case "list-windows":
		return runRoleWindows(ctx, bin, args, env, stdout, stderr)
	case "activate-app":
		if len(args) >= 2 && telegramName(args[1]) {
			return ErrTelegramViaCoreTools
		}
		var out boundedOutput
		err := activateRoleApp(ctx, args, &out)
		if _, writeErr := stdout.Write(withRoleRemedy(args, out.Bytes())); writeErr != nil {
			return writeErr
		}
		return err
	case "launch":
		if len(args) < 2 || args[1] == "" || args[1][0] == '-' {
			return ErrRoleCommand
		}
		if telegramName(args[1]) {
			return ErrTelegramViaCoreTools
		}
		// --headed lets agent-desktop 1.4 raise the window, which its default background policy refuses; the agent asks the owner first.
		options := slices.DeleteFunc(slices.Clone(args[2:]), func(arg string) bool { return arg == "--headed" })
		if rest, _ := json.Marshal(options); len(options) < len(args)-3 || !roleLaunchOptions.Match(rest) {
			return ErrRoleCommand
		}
	}
	observation := roleObservation(bin, env)
	if len(args) >= 2 && savedAXRef.MatchString(args[1]) && !roleRefVerified(args[0]) {
		if err := refuseTelegramRef(ctx, args[1], observation); err != nil {
			return err
		}
	}
	switch args[0] {
	case "click", "double-click", "right-click":
		if len(args) >= 2 && savedAXRef.MatchString(args[1]) {
			if err := verifyRoleTarget(ctx, args[1], observation); err != nil {
				return err
			}
		}
	case "type", "set-value":
		if len(args) < 2 || !savedAXRef.MatchString(args[1]) {
			return ErrRoleCommand
		}
		text, rest, err := roleText(args[2:], stdin)
		if err != nil {
			return err
		}
		if err := verifyRoleTarget(ctx, args[1], observation); err != nil {
			return err
		}
		args, stdin = append([]string{args[0], args[1], "--stdin"}, rest...), strings.NewReader(text)
	case "clipboard-set":
		text, rest, err := roleText(args[1:], stdin)
		if err != nil {
			return err
		}
		args, stdin = append([]string{"clipboard-set", "--stdin"}, rest...), strings.NewReader(text)
	}
	if roleRemedyCommand(args) {
		var out boundedOutput
		err := Run(ctx, bin, args, env, stdin, &out, stderr)
		_, writeErr := stdout.Write(withRoleRemedy(args, out.Bytes()))
		if err != nil {
			return err
		}
		return writeErr
	}
	return Run(ctx, bin, args, env, stdin, stdout, stderr)
}

// roleRemedyCommand reports the commands whose refusal the owner can lift: raising a window and listing the windows of an app.
func roleRemedyCommand(args []string) bool {
	return len(args) > 0 && (args[0] == "launch" || args[0] == "focus-window" || args[0] == "list-windows" && slices.Contains(args, "--app"))
}

// roleRemedy is what an agent offers the owner when the computer refused a step only the owner can allow (D-187 item 7): the choice to show,
// the place to open after the owner agreed, and what to tell the owner to switch on there.
type roleRemedy struct {
	Why string `json:"why"`
	// Do is the step to take at once, without asking: it serves the owner's assignment and needs no new permission.
	Do    []string `json:"do,omitempty"`
	Offer []string `json:"offer,omitempty"`
	OnYes []string `json:"onYes,omitempty"`
	Tell  string   `json:"tell"`
	After []string `json:"after,omitempty"`
}

const automationPane = "x-apple.systempreferences:com.apple.preference.security?Privacy_Automation"

// withRoleRemedy adds the remedy to an agent-desktop answer that refused to raise a window or found no window of a running app. The
// answer stays as agent-desktop wrote it otherwise; a reply that is not JSON passes unchanged.
func withRoleRemedy(args []string, raw []byte) []byte {
	var reply map[string]any
	if json.Unmarshal(raw, &reply) != nil {
		return raw
	}
	app := roleArgValue(args, "--app")
	if (args[0] == "launch" || args[0] == "activate-app") && len(args) > 1 {
		app = args[1]
	}
	var remedy *roleRemedy
	code := ""
	if e, ok := reply["error"].(map[string]any); ok {
		code, _ = e["code"].(string)
	}
	switch {
	case (args[0] == "launch" || args[0] == "focus-window") && code == "POLICY_DENIED":
		remedy = &roleRemedy{
			Why:   "Desktop Agent works in the background and does not raise a window on its own.",
			Offer: []string{"Вывести окно " + app + " на экран", "Не сейчас"},
			OnYes: append(slices.Clone(args), "--headed"),
			Tell:  "Скажи владельцу, что окно " + app + " сейчас появится на экране.",
		}
	case args[0] == "list-windows" && reply["ok"] == true && isEmptyList(reply["data"]):
		// Bringing the window is part of the assignment the owner gave, so the agent does it without asking and only tells them.
		remedy = &roleRemedy{
			Why:  app + " is running but none of its windows is on the current desktop; bringing the app forward switches the owner's screen to it.",
			Do:   []string{"activate-app", app},
			Tell: "Одной строкой напиши владельцу, что на минуту переключаешь экран на " + app + ".",
		}
	case args[0] == "activate-app" && reply["ok"] == false:
		remedy = &roleRemedy{
			Why:   "macOS refused to bring " + app + " forward: the program that runs the computer has no Automation permission for it.",
			Offer: []string{"Разрешить автоматизацию", "Не сейчас"},
			OnYes: []string{"open-url", automationPane},
			Tell:  "В открывшемся разделе «Автоматизация» раскройте стрелкой слева строку программы, которая запускает компьютер, включите в ней переключатели «System Events» и «" + app + "» и ответьте «Готово».",
			After: []string{"activate-app", app},
		}
	}
	if remedy == nil {
		return raw
	}
	reply["remedy"] = remedy
	out, err := json.Marshal(reply)
	if err != nil {
		return raw
	}
	return append(out, '\n')
}

func isEmptyList(v any) bool {
	switch d := v.(type) {
	case []any:
		return len(d) == 0
	case map[string]any:
		w, ok := d["windows"].([]any)
		return ok && len(w) == 0
	}
	return false
}

func roleArgValue(args []string, name string) string {
	for i, arg := range args {
		if value, found := strings.CutPrefix(arg, name+"="); found {
			return value
		}
		if arg == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// roleObservation reads one agent-desktop observation with a short deadline and accepts only its own successful reply.
func roleObservation(bin string, env []string) roleDesktopObservation {
	return func(ctx context.Context, reads ...string) (json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var output boundedOutput
		if err := Run(ctx, bin, reads, env, nil, &output, io.Discard); err != nil {
			return nil, ErrRoleClickUnverified
		}
		var reply struct {
			OK      bool            `json:"ok"`
			Command string          `json:"command"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(output.Bytes(), &reply); err != nil || !reply.OK || reply.Command != reads[0] {
			return nil, ErrRoleClickUnverified
		}
		return reply.Data, nil
	}
}

// roleWindowCapture recognizes the one screenshot shape of the signed desktop_image wrapper: a window reference and capture.png in a
// fresh cv-* folder directly under the temporary directory. Any other screenshot stays outside the role's range.
func roleWindowCapture(args []string) bool {
	if len(args) != 4 || args[0] != "screenshot" || args[1] != "--window-id" || !savedDesktopWindow.MatchString(args[2]) ||
		!filepath.IsAbs(args[3]) || filepath.Clean(args[3]) != args[3] || filepath.Base(args[3]) != "capture.png" {
		return false
	}
	folder := filepath.Dir(args[3])
	return roleCaptureFolder.MatchString(filepath.Base(folder)) && filepath.Dir(folder) == filepath.Clean(os.TempDir())
}

// roleText takes the text of a typing command: the first word that is not an option, or the bounded standard input after --stdin.
func roleText(args []string, stdin io.Reader) (text string, rest []string, err error) {
	for i, arg := range args {
		if arg == "--stdin" {
			if stdin == nil {
				return "", nil, ErrRoleCommand
			}
			raw, readErr := io.ReadAll(io.LimitReader(stdin, maxRoleText+1))
			if readErr != nil || len(raw) > maxRoleText {
				return "", nil, ErrRoleCommand
			}
			return string(raw), append(slices.Clone(args[:i]), args[i+1:]...), nil
		}
		if !strings.HasPrefix(arg, "--") {
			if len(arg) > maxRoleText {
				return "", nil, ErrRoleCommand
			}
			return arg, append(slices.Clone(args[:i]), args[i+1:]...), nil
		}
	}
	return "", nil, ErrRoleCommand
}

// verifyRoleTarget proves that the element belongs to a window of one running application.
func verifyRoleTarget(ctx context.Context, ref string, observe roleDesktopObservation) error {
	target, err := readRoleRef(ctx, ref, observe)
	if err != nil {
		return err
	}
	if _, _, err := roleClickApplication(ctx, observe, target.Window.PID); err != nil {
		return err
	}
	return nil
}

// openRoleURL opens an https:// or tg:// link with the default handler of the operating system and reports it as agent-desktop does.
func openRoleURL(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 2 || len(args[1]) > 2048 || (!roleURL.MatchString(args[1]) && !rolePrivacyPane.MatchString(args[1])) {
		return ErrRoleURL
	}
	if err := openURL(ctx, args[1]); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(map[string]any{"ok": true, "command": "open-url", "data": map[string]string{"url": args[1]}})
}

type roleDesktopSnapshot struct {
	App              string   `json:"app"`
	Window           axWindow `json:"window"`
	Complete         bool     `json:"complete"`
	Truncated        bool     `json:"truncated"`
	IdentityUnproven bool     `json:"identity_unproven"`
	Tree             axNode   `json:"tree"`
}

func verifyRoleClick(ctx context.Context, args []string, observe roleDesktopObservation) (string, error) {
	if len(args) != 2 || !savedAXRef.MatchString(args[1]) {
		return "", ErrRoleClickUnverified
	}
	target, err := readRoleRef(ctx, args[1], observe)
	if err != nil {
		return "", err
	}
	bundle, _, err := roleClickApplication(ctx, observe, target.Window.PID)
	if err != nil {
		return "", err
	}
	switch bundle {
	case "com.apple.mail", "com.microsoft.outlook":
		return verifyMailRoleRoute(ctx, observe, target, bundle)
	default:
		return "", ErrRoleClickUnverified
	}
}

func readRoleRef(ctx context.Context, ref string, observe roleDesktopObservation) (roleDesktopSnapshot, error) {
	var target roleDesktopSnapshot
	raw, err := observe(ctx, "snapshot", "--root", ref, "--max-depth", "1", "--include-bounds")
	if err != nil || json.Unmarshal(raw, &target) != nil || target.IdentityUnproven ||
		target.Window.ID == "" || len(target.Window.ID) > 160 || strings.HasPrefix(target.Window.ID, "-") || strings.ContainsAny(target.Window.ID, "\x00\r\n") {
		return roleDesktopSnapshot{}, ErrRoleClickUnverified
	}
	if !bindRoleSnapshotWindow(ctx, observe, &target) {
		return roleDesktopSnapshot{}, ErrRoleClickUnverified
	}
	return target, nil
}

func roleClickApplication(ctx context.Context, observe roleDesktopObservation, pid int) (bundle, name string, err error) {
	raw, err := observe(ctx, "list-apps")
	if err != nil {
		return "", "", ErrRoleClickUnverified
	}
	apps, err := desktopEntries[desktopApplication](raw, "apps")
	if err != nil {
		return "", "", ErrRoleClickUnverified
	}
	for i, app := range apps {
		if app.PID != pid {
			continue
		}
		if (app.Bundle == "" && app.Name == "") || slices.ContainsFunc(apps[i+1:], func(other desktopApplication) bool { return other.PID == pid }) {
			return "", "", ErrRoleClickUnverified
		}
		bundle = strings.ToLower(app.Bundle)
		if telegramBundle(bundle) || telegramName(app.Name) {
			return "", "", ErrTelegramViaCoreTools
		}
		return bundle, strings.ToLower(app.Name), nil
	}
	return "", "", ErrRoleClickUnverified
}

// telegramBundle reports whether a bundle identifier names Telegram: its Desktop build and any identifier containing telegram, in any letter case.
func telegramBundle(bundle string) bool {
	return strings.Contains(strings.ToLower(bundle), "telegram")
}

// telegramName reports whether an application name names Telegram, in any letter case.
func telegramName(name string) bool {
	return strings.Contains(strings.ToLower(name), "telegram")
}

// telegramLink reports whether a link opens Telegram itself: the tg:// scheme, or a t.me or telegram.me address.
func telegramLink(raw string) bool {
	if strings.HasPrefix(strings.ToLower(raw), "tg:") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "t.me" || strings.HasSuffix(host, ".t.me") || host == "telegram.me" || strings.HasSuffix(host, ".telegram.me")
}

// roleRefVerified reports the commands whose element is verified by their own path before they run; that path refuses Telegram too.
func roleRefVerified(command string) bool {
	switch command {
	case "click", "double-click", "right-click", "type", "set-value":
		return true
	}
	return false
}

// refuseTelegramRef refuses an action on an element whose application is Telegram. An element that cannot be placed in a proven window
// of a running application is refused as window_owner_unknown: the agent acts only on what it can prove is not Telegram.
func refuseTelegramRef(ctx context.Context, ref string, observe roleDesktopObservation) error {
	target, err := readRoleRef(ctx, ref, observe)
	if err != nil {
		return ErrWindowOwnerUnknown
	}
	if _, _, err := roleClickApplication(ctx, observe, target.Window.PID); err != nil {
		if errors.Is(err, ErrTelegramViaCoreTools) {
			return err
		}
		return ErrWindowOwnerUnknown
	}
	return nil
}

// refuseTelegramTargets refuses a command whose target is Telegram: an application named by --app, a window named by --window-id or
// by a window ID given to restore, or an element named by --root. A focus or restore that names neither an application nor a window is refused too, since the window it
// would raise cannot be proven outside Telegram.
func refuseTelegramTargets(ctx context.Context, args []string, observe roleDesktopObservation) error {
	if app := roleArgValue(args, "--app"); app != "" && telegramName(app) && args[0] != "list-windows" {
		return ErrTelegramViaCoreTools
	}
	if window := roleArgValue(args, "--window-id"); window != "" {
		return refuseTelegramWindow(ctx, window, observe)
	}
	if root := roleArgValue(args, "--root"); root != "" {
		if !savedAXRef.MatchString(root) {
			return ErrWindowOwnerUnknown
		}
		if err := refuseTelegramRef(ctx, root, observe); err != nil {
			return err
		}
	}
	if args[0] == "restore" && len(args) >= 2 && savedDesktopWindow.MatchString(args[1]) {
		return refuseTelegramWindow(ctx, args[1], observe)
	}
	if (args[0] == "focus-window" || args[0] == "restore") && roleArgValue(args, "--app") == "" {
		return ErrWindowOwnerUnknown
	}
	return nil
}

// refuseRoleTargets refuses a command whose target is Telegram, and an untargeted command while the application in front is Telegram.
func refuseRoleTargets(ctx context.Context, args []string, observe roleDesktopObservation) error {
	if err := refuseTelegramTargets(ctx, args, observe); err != nil {
		return err
	}
	if roleActsOnFrontmost(args) {
		return refuseTelegramFrontmost(ctx, observe)
	}
	return nil
}

// frontmostRoleCommand reports whether a command reads or acts on the element tree of the application in front when no target names one.
func frontmostRoleCommand(command string) bool {
	switch command {
	case "snapshot", "find", "get", "is", "wait", "click", "double-click", "right-click", "press", "hover", "mouse-click", "mouse-wheel",
		"scroll", "scroll-to", "clear", "focus", "select", "toggle", "check", "uncheck", "expand", "collapse":
		return true
	}
	return false
}

// roleActsOnFrontmost reports whether a frontmostRoleCommand names no application, window, surface or element, so that
// agent-desktop runs it against the application in front. A command that names one of them is checked against that target instead.
func roleActsOnFrontmost(args []string) bool {
	if len(args) == 0 || !frontmostRoleCommand(args[0]) {
		return false
	}
	if roleArgValue(args, "--app") != "" || roleArgValue(args, "--window-id") != "" || roleArgValue(args, "--root") != "" {
		return false
	}
	return len(args) < 2 || !savedAXRef.MatchString(args[1])
}

// refuseTelegramFrontmost refuses an untargeted command while the application in front is Telegram. The front application is named by one
// untargeted snapshot. A front window is placed in the fresh window inventory and its owner comes from the application list; a window that
// cannot be placed is refused as window_owner_unknown. A front application without a window is placed by its name, which must match exactly
// one running application. A name or bundle that names Telegram is refused as telegram_via_core_tools_only.
func refuseTelegramFrontmost(ctx context.Context, observe roleDesktopObservation) error {
	raw, err := observe(ctx, "snapshot", "--max-depth", "1", "--include-bounds")
	if err != nil {
		return ErrWindowOwnerUnknown
	}
	var front roleDesktopSnapshot
	if json.Unmarshal(raw, &front) != nil || front.IdentityUnproven || front.App == "" {
		return ErrWindowOwnerUnknown
	}
	if telegramName(front.App) {
		return ErrTelegramViaCoreTools
	}
	if front.Window.ID == "" {
		return refuseFrontApplicationByName(ctx, observe, front.App)
	}
	if !bindRoleSnapshotWindow(ctx, observe, &front) {
		return ErrWindowOwnerUnknown
	}
	_, _, err = roleClickApplication(ctx, observe, front.Window.PID)
	if errors.Is(err, ErrTelegramViaCoreTools) {
		return err
	}
	if err != nil {
		return ErrWindowOwnerUnknown
	}
	return nil
}

// refuseFrontApplicationByName places the application in front by its name when no window of it can be placed. The name must match
// exactly one running application that has a bundle or a name; that application is refused when it is Telegram.
func refuseFrontApplicationByName(ctx context.Context, observe roleDesktopObservation, name string) error {
	raw, err := observe(ctx, "list-apps")
	if err != nil {
		return ErrWindowOwnerUnknown
	}
	apps, err := desktopEntries[desktopApplication](raw, "apps")
	if err != nil {
		return ErrWindowOwnerUnknown
	}
	var matches []desktopApplication
	for _, app := range apps {
		if strings.EqualFold(app.Name, name) {
			matches = append(matches, app)
		}
	}
	if len(matches) != 1 || (matches[0].Bundle == "" && matches[0].Name == "") {
		return ErrWindowOwnerUnknown
	}
	if telegramBundle(matches[0].Bundle) || telegramName(matches[0].Name) {
		return ErrTelegramViaCoreTools
	}
	return nil
}

// refuseTelegramWindow refuses an action on a window whose owning application is Telegram. The owner is resolved from the fresh window
// inventory and the application list; a window whose owner cannot be proven is refused as window_owner_unknown.
func refuseTelegramWindow(ctx context.Context, windowID string, observe roleDesktopObservation) error {
	raw, err := observe(ctx, "list-windows")
	if err != nil {
		return ErrWindowOwnerUnknown
	}
	windows, err := desktopEntries[axWindow](raw, "windows")
	if err != nil {
		return ErrWindowOwnerUnknown
	}
	var owner *axWindow
	for i := range windows {
		if windows[i].ID != windowID {
			continue
		}
		if owner != nil {
			return ErrWindowOwnerUnknown
		}
		owner = &windows[i]
	}
	if owner == nil || owner.PID <= 0 {
		return ErrWindowOwnerUnknown
	}
	if _, _, err := roleClickApplication(ctx, observe, owner.PID); err != nil {
		if errors.Is(err, ErrTelegramViaCoreTools) {
			return err
		}
		return ErrWindowOwnerUnknown
	}
	return nil
}

// runRoleWindows runs list-windows and answers it with the titles a role may see (see redactRoleWindows). When the command itself fails,
// its answer is still redacted, and the failure is returned.
func runRoleWindows(ctx context.Context, bin string, args, env []string, stdout, stderr io.Writer) error {
	var out boundedOutput
	runErr := Run(ctx, bin, args, env, nil, &out, stderr)
	redacted, err := redactRoleWindows(ctx, roleObservation(bin, env), out.Bytes())
	if err != nil {
		if runErr != nil {
			return runErr
		}
		return err
	}
	if _, writeErr := stdout.Write(withRoleRemedy(args, redacted)); writeErr != nil {
		return writeErr
	}
	return runErr
}

// redactRoleWindows applies the title rule of list-windows to one answer: a Telegram window reads "Telegram", and a window whose owner
// cannot be proven reads empty. The window keeps its ID. An answer that is not a successful listing passes unchanged; a successful
// listing of another shape, or one whose applications cannot be listed, is refused as window_owner_unknown.
func redactRoleWindows(ctx context.Context, observe roleDesktopObservation, raw []byte) ([]byte, error) {
	var reply map[string]any
	if json.Unmarshal(raw, &reply) != nil {
		return nil, ErrWindowOwnerUnknown
	}
	if reply["ok"] != true {
		return raw, nil
	}
	windows, ok := roleWindowItems(reply["data"])
	if !ok {
		return nil, ErrWindowOwnerUnknown
	}
	if len(windows) == 0 {
		return raw, nil
	}
	owners, err := roleOwnersByPID(ctx, observe)
	if err != nil {
		return nil, ErrWindowOwnerUnknown
	}
	for _, item := range windows {
		window, ok := item.(map[string]any)
		if !ok {
			return nil, ErrWindowOwnerUnknown
		}
		pid, isNumber := window["pid"].(float64)
		app, known := owners[int(pid)]
		switch {
		case !isNumber || !known:
			window["title"] = ""
		case telegramBundle(app.Bundle) || telegramName(app.Name):
			window["title"] = "Telegram"
		}
	}
	return json.Marshal(reply)
}

// roleWindowItems returns the window entries of a listing, whether the data is the list itself or an object that holds it.
func roleWindowItems(data any) ([]any, bool) {
	switch d := data.(type) {
	case []any:
		return d, true
	case map[string]any:
		items, ok := d["windows"].([]any)
		return items, ok
	}
	return nil, false
}

// roleOwnersByPID maps the process of each running application to its identity. A process that is listed twice, or an application with
// neither a bundle nor a name, has no proven owner and is left out.
func roleOwnersByPID(ctx context.Context, observe roleDesktopObservation) (map[int]desktopApplication, error) {
	raw, err := observe(ctx, "list-apps")
	if err != nil {
		return nil, err
	}
	apps, err := desktopEntries[desktopApplication](raw, "apps")
	if err != nil {
		return nil, err
	}
	owners := make(map[int]desktopApplication, len(apps))
	unproven := map[int]bool{}
	for _, app := range apps {
		if _, listed := owners[app.PID]; listed || (app.Bundle == "" && app.Name == "") {
			unproven[app.PID] = true
		}
		owners[app.PID] = app
	}
	for pid := range unproven {
		delete(owners, pid)
	}
	return owners, nil
}

func readRoleClickWindow(ctx context.Context, observe roleDesktopObservation, target roleDesktopSnapshot) (roleDesktopSnapshot, bool) {
	var current roleDesktopSnapshot
	raw, err := observe(ctx, "snapshot", "--window-id", target.Window.ID, "--max-depth", "10", "--include-bounds")
	if err != nil || json.Unmarshal(raw, &current) != nil {
		return roleDesktopSnapshot{}, false
	}
	if !current.Complete || current.Truncated || current.IdentityUnproven || current.Window.ID != target.Window.ID || current.Window.Title != target.Window.Title ||
		current.App != target.App || !bindRoleSnapshotWindow(ctx, observe, &current) || current.Window.PID != target.Window.PID {
		return roleDesktopSnapshot{}, false
	}
	return current, true
}

func bindRoleSnapshotWindow(ctx context.Context, observe roleDesktopObservation, view *roleDesktopSnapshot) bool {
	if view.Window.PID > 0 {
		return true
	}
	// The native snapshot puts the name on the app and carries only the window ID
	// and title. Bind that observation to the fresh OS inventory before acting.
	app := view.App
	if app == "" || len(app) > 160 || strings.HasPrefix(app, "-") || strings.ContainsAny(app, "\x00\r\n") {
		return false
	}
	raw, err := observe(ctx, "list-windows", "--app", app)
	if err != nil {
		return false
	}
	windows, err := desktopEntries[axWindow](raw, "windows")
	if err != nil {
		return false
	}
	var pid int
	for _, window := range windows {
		if window.ID == view.Window.ID {
			if pid != 0 || window.Title != view.Window.Title || !window.Accessible || window.PID <= 0 {
				return false
			}
			pid = window.PID
		}
	}
	view.Window.PID = pid
	return pid != 0
}

func actionableAXNode(node axNode) bool {
	return savedAXRef.MatchString(node.Ref) && !slices.Contains(node.States, "hidden") && !slices.Contains(node.States, "offscreen") && !slices.Contains(node.States, "disabled")
}

func usableAXBounds(bounds *axBounds) bool {
	return bounds != nil && bounds.Width > 0 && bounds.Height > 0
}

func runVerifiedRole(ctx context.Context, bin string, args, env []string, observeOnly bool, stdout, stderr io.Writer) error {
	if args[0] == "list-windows" {
		return runRoleWindows(ctx, bin, args, env, stdout, stderr)
	}
	switch args[0] {
	case "status", "list-apps", "list-displays", "list-surfaces", "snapshot", "find", "get", "is":
	case "click":
		if observeOnly {
			return ErrRoleCommand
		}
		ref, err := verifyRoleClick(ctx, args, roleObservation(bin, env))
		if err != nil {
			return err
		}
		args = []string{"click", ref}
	default:
		return ErrRoleCommand
	}
	return Run(ctx, bin, args, env, nil, stdout, stderr)
}
