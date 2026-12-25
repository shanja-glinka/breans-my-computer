package worksession

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

func computerDesktopInstructions(wrapper string) string {
	command := shellQuote(wrapper)
	return "Ты работаешь на выбранном личном компьютере владельца. Сначала установи фактическое состояние ядра Breans, процессов и доступных команд. Не подменяй результат проверки настройкой или воспоминанием. " +
		"По просьбе владельца наблюдай за указанной задачей или приложением, согласуй условие остановки и вмешательства. Не обещай фоновое наблюдение, если нет работающего механизма продолжения. Остановись при отмене или передаче управления. " +
		"Проверяй путь и текущую версию перед правкой файла, сохраняй чужие изменения, сверяй результат по факту. Не раскрывай содержимое ключей и входов. " +
		"Для рабочего стола вызывай из оболочки " + command + " desktop status для проверки установки и разрешений. " +
		"Для наблюдения и действий используй " + clisupport.ManagedDesktopRoleEnv + "=" + clisupport.ManagedDesktopCooperator + " " + command + " desktop run: начни с list-windows и snapshot --app <приложение>, " +
		"бери свежие @ref из дерева и после каждого действия перечитывай состояние. Выполняй ввод только по поручению владельца. " +
		"При desktop_busy дождись передачи управления и начни с нового наблюдения. При отказе ОС следуй подсказке о разрешении. " +
		"В этом сохраняемом сеансе используй дерево доступности. Запросы снимков, чтение файлов снимков и вывод их данных в чат запрещены."
}

func (l Launcher) computerDesktopCodexArgs(argv []string) []string {
	if filepath.IsAbs(l.DesktopWrapper) {
		argv = append(argv, "-c", "developer_instructions="+strconv.Quote(computerDesktopInstructions(l.DesktopWrapper)))
	}
	// Persistent panes use the managed wrapper for all GUI input and screenshot-free observation.
	argv = append(argv, "-c", "features.computer_use=false", "-c", `mcp_servers.computer_use.enabled_tools=["list_apps"]`)
	if l.ComputerUseAvailable && filepath.IsAbs(l.Self) {
		argv = append(argv, "-c", "mcp_servers.computer_use.command="+strconv.Quote(l.Self),
			"-c", `mcp_servers.computer_use.args=["-action",`+strconv.Quote(clisupport.CodexDesktopCatalogueAction)+`]`,
			"-c", `mcp_servers.computer_use.default_tools_approval_mode="auto"`)
	} else {
		argv = append(argv, "-c", "mcp_servers.computer_use.enabled=false")
	}
	return argv
}

// computerArgv starts the CLI through the account's login shell with the same
// clean environment as the owner's terminal. No service environment survives env -i
// except the provider sign-in folders the program runs with (providerHomeEnv) and its PATH (programPath).
func computerArgv(key, dir string, argv, env []string) ([]string, error) {
	l := NewShellLauncher(ShellLauncherConfig{})
	base, err := l.ShellArgv(key)
	if err != nil {
		return nil, err
	}
	a, err := l.Account()
	if err != nil {
		return nil, err
	}
	if dir != a.Home {
		return nil, ErrInvalid
	}
	shell, err := l.Shell(a)
	if err != nil {
		return nil, err
	}
	i := slices.Index(base, shell)
	if i < 0 {
		return nil, ErrInvalid
	}
	// The folders of the owner's sign-in the program itself runs with (CLAUDE_CONFIG_DIR, CODEX_HOME) pass into the clean environment:
	// without them the CLI reads its default folder, where the chosen sign-in is not, and stops at its login screen (9.12, live check).
	base = append(slices.Clip(base[:i]), providerHomeEnv(env)...)
	// The program's PATH replaces the system default: it is the owner's PATH the program was installed with, where its CLI and a
	// profile launcher's own CLI are found. A login shell that sets PATH only in its interactive rc file (zsh: ~/.zshrc) leaves the
	// default otherwise, and a launcher such as claude-work, which runs "claude" by name, stops with 127 (9.12, live check).
	if path, ok := programPath(env); ok {
		for n, kv := range base {
			if strings.HasPrefix(kv, "PATH=") {
				base[n] = path
			}
		}
	}
	var command strings.Builder
	command.WriteString("exec")
	for _, arg := range argv {
		command.WriteByte(' ')
		command.WriteString(shellQuote(arg))
	}
	// csh and tcsh take -l only alone (as ShellArgv knows): they run the command without -l and read their rc file, the
	// other shells start as a login shell so the account's profile sets PATH.
	if b := filepath.Base(shell); b == "csh" || b == "tcsh" {
		return append(base, shell, "-c", command.String()), nil
	}
	return append(base, shell, "-l", "-c", command.String()), nil
}

// programPath returns PATH=<the program's PATH>: the last value in env, when it is set and carries no control character.
func programPath(env []string) (string, bool) {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			value = v
		}
	}
	if value == "" || strings.ContainsAny(value, "\x00\n\r\t") {
		return "", false
	}
	return "PATH=" + value, true
}

// providerHomeNames are the variables that name the folder of a provider's sign-in; only they cross into the clean environment of a
// session on the owner's computer.
var providerHomeNames = []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} //nolint:gochecknoglobals // a constant set, never written

// providerHomeEnv returns the provider sign-in folders set in env, each once (the last value wins, as for a process): an absolute,
// clean path only, so nothing else of the program's environment reaches the shell.
func providerHomeEnv(env []string) []string {
	var out []string
	for _, name := range providerHomeNames {
		value := ""
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, name+"="); ok {
				value = v
			}
		}
		if value == "" || !filepath.IsAbs(value) || filepath.Clean(value) != value || strings.ContainsAny(value, "\x00\n\r\t") {
			continue
		}
		out = append(out, name+"="+value)
	}
	return out
}

// acceptComputerConsent preserves the account's existing config while seeding
// the one-time bypass consent and the trust of the session folder dir. It runs only for an explicitly authorized computer launch.
func acceptComputerConsent(home, dir string) error {
	path := filepath.Join(home, ".claude.json")
	config := map[string]json.RawMessage{}
	raw, err := os.ReadFile(path) //nolint:gosec // the account's own CLI config in its home, a fixed name under a resolved home
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(raw) > 0 && json.Unmarshal(raw, &config) != nil {
		return errors.New("invalid Claude account configuration")
	}
	if config == nil {
		return errors.New("invalid Claude account configuration")
	}
	projects := map[string]json.RawMessage{}
	if p, ok := config["projects"]; ok && string(p) != "null" {
		if json.Unmarshal(p, &projects) != nil || projects == nil {
			return errors.New("invalid Claude account configuration")
		}
	}
	project := map[string]json.RawMessage{}
	if p, ok := projects[dir]; ok && json.Unmarshal(p, &project) != nil || project == nil {
		return errors.New("invalid Claude account configuration")
	}
	if string(config["bypassPermissionsModeAccepted"]) == "true" && string(project["hasTrustDialogAccepted"]) == "true" {
		return nil
	}
	config["bypassPermissionsModeAccepted"] = json.RawMessage("true")
	// The CLI asks again to trust the home folder in every session and keeps a "yes" for that session only; a trust recorded
	// for the folder is honored, so the computer's session, which runs in the account home, opens straight to its prompt.
	project["hasTrustDialogAccepted"] = json.RawMessage("true")
	if projects[dir], err = json.Marshal(project); err != nil {
		return err
	}
	if config["projects"], err = json.Marshal(projects); err != nil {
		return err
	}
	raw, err = json.Marshal(config)
	if err != nil {
		return err
	}
	folder, err := safefile.Open(context.Background(), home)
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	return folder.Replace(context.Background(), ".claude.json", raw, 0o600)
}
