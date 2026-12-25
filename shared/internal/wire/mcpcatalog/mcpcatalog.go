// Package mcpcatalog is the closed catalogue of the MCP tools a Work role may be granted and the check that no action
// ever passes it (IMPL-067 B4 item 15, D-113). It is a shared contract of two services that may not import each other's
// domain: Core validates a role's capabilities against it when roles are installed, and the host announces and grants
// only what it lists. It lives under wire, standard library only, so both sides read the same list.
package mcpcatalog

import (
	"slices"
	"strings"
)

// MCPServerDevOps is the name of the DevOps MCP server in capability names ("mcp:devops:<tool>").
const MCPServerDevOps = "devops"

// mcpCatalog is the closed catalogue of the MCP tools a Work role may be granted (IMPL-067 B4 item 15, D-113): tools of
// the DevOps MCP server by the exact names its tools/list announces (dotted, as devops-mcp 0.3.0 declares them). Every
// entry is annotated read-only by the server and, in its implementation, only reads: it changes nothing on the stand and
// writes no file, ledger or cache of the MCP. That leaves out, on purpose, pm2.diagnose and load.diagnose (they save a
// report bundle by default), incident.progress and recovery.inspect (they write the investigation record and the
// attempt ledger), alerts.inspect (it runs a CLI on the stand with caller-chosen arguments) and everything that acts.
// The catalogue is a function, not a variable, so no package state is writable. The Core roles and the host read this
// one list, so the two cannot disagree about what a role may name.
func mcpCatalog() map[string][]string {
	return map[string][]string{
		MCPServerDevOps: {
			"alerts.catalog", "cron.list", "db.check", "devops.doctor", "docker.logs", "docker.ps", "incident.check",
			"nginx.list_sites", "nginx.tail", "pm2.list", "pm2.logs", "recovery.catalog", "runtime.inspect", "safety.get",
			"stand.list", "system.health", "tools.list", "workspace.get",
		},
	}
}

// MCPCatalogTools returns the tool names of the closed catalogue for the server, sorted; an unknown server has none.
func MCPCatalogTools(server string) []string { //nolint:revive // The exported name is used by Core and the host; renaming a public name is outside a lint fix.
	out := slices.Clone(mcpCatalog()[server])
	slices.Sort(out)
	return out
}

// actionWords are the words that mark a tool as one that acts; a tool whose name has one of them as a word (names
// split at every character that is not a lower-case letter or a digit, so "pm2.restart" and "pm2_restart" split alike)
// is refused even when the catalogue lists it, so a mistaken catalogue entry cannot grant an action (defence in depth).
func actionWords() []string {
	return []string{
		"remediation", "execute", "exec", "restart", "reload", "repair", "apply", "install", "configure", "create", "delete",
		"remove", "upsert", "update", "set", "grant", "upload", "sync", "write", "deploy", "kill", "stop", "start", "run",
		"refresh", "select", "init", "mirror", "mutate", "revoke", "rotate", "drop", "send", "post", "put", "patch", "reset",
		"compose", "del", "add", "restore", "rollback", "clean", "cleanup", "terminate", "insert", "edit", "change", "enable",
		"disable", "schedule", "trigger", "fix", "service", "panel", "secrets", "capture", "collect", "download", "generate", "diagnose",
		"progress", "audit", "scan", "triage",
	}
}

// ActionTool reports whether the tool name marks an action (a change), which no role may be granted.
func ActionTool(tool string) bool {
	words := strings.FieldsFunc(tool, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	for _, w := range words {
		if slices.Contains(actionWords(), w) {
			return true
		}
	}
	return false
}

// MCPAllowed reports whether the tool of the server is in the closed catalogue and is not an action.
func MCPAllowed(server, tool string) bool {
	if ActionTool(tool) {
		return false
	}
	return slices.Contains(mcpCatalog()[server], tool)
}

// MCPCapability is the capability name of one MCP tool: "mcp:<server>:<tool>".
func MCPCapability(server, tool string) string { return "mcp:" + server + ":" + tool }

// The names of the two work folder capabilities. The wire package of the work bridge owns them
// (workbridgev1.CapabilityWorkspaceRead and CapabilityWorkspaceWrite); this package is standard library only and cannot
// import it, so a test of the work bridge side compares the two.
const (
	capabilityWorkspaceRead  = "workspace.read"
	capabilityWorkspaceWrite = "workspace.write"
)

// UnknownDescription is what is said of a capability the catalogue has no description of: it is marked unknown and never
// guessed from its name (D-122 item 2).
const UnknownDescription = "описание неизвестно"

// toolDescriptions is the one-line description of each tool of the closed catalogue, in the words of a person who has to
// choose skills for a role (D-122): what the tool shows, never how to call it. Every tool of [mcpCatalog] has one, and a
// test holds the two lists together. It is a function, not a variable, like the catalogue.
func toolDescriptions() map[string]string {
	return map[string]string{
		"alerts.catalog":   "каталог операций установки и управления оповещениями и ссылок на секреты; только описание, ничего не меняет",
		"cron.list":        "список задач cron пользователя и системы на стенде",
		"db.check":         "проверка доступности и состояния Redis, Postgres и Mongo на стенде (по возможности)",
		"devops.doctor":    "самопроверка DevOps MCP: подключение, доступность секретов, режим sudo, сценарии, свежесть описи стенда, настройка инструментов",
		"docker.logs":      "чтение логов контейнера или сервиса Docker",
		"docker.ps":        "список контейнеров Docker и их состояние",
		"incident.check":   "первичный разбор сбоя: вероятная причина, доказательства и какие инструменты смотреть дальше",
		"nginx.list_sites": "перечень виртуальных хостов nginx и их соответствие upstream и server_name",
		"nginx.tail":       "хвост логов nginx (ошибок и доступа)",
		"pm2.list":         "список процессов PM2 и их состояние",
		"pm2.logs":         "чтение логов процесса PM2",
		"recovery.catalog": "список заранее одобренных процедур восстановления, их ресурсов и проверок; сам по себе каталог ничего не разрешает",
		"runtime.inspect":  "осмотр одного процесса PM2, службы systemd или контейнера Docker и, при желании, готовности по локальному HTTP, без чтения логов приложения",
		"safety.get":       "режим безопасности текущего сеанса DevOps MCP",
		"stand.list":       "список известных стендов из настроек DevOps MCP",
		"system.health":    "быстрые показатели состояния системы стенда",
		"tools.list":       "действующая настройка инструментов DevOps MCP: режим, группы и перечень включённых",
		"workspace.get":    "текущий рабочий каталог, с которым работает DevOps MCP",
	}
}

// CapabilityDescription returns the one-line description of a capability a role may name or a run may be granted: the two
// work folder capabilities and each "mcp:<server>:<tool>" of the closed catalogue. The second result is false for a name
// the catalogue does not know; the description is then [UnknownDescription].
func CapabilityDescription(name string) (string, bool) {
	switch name {
	case capabilityWorkspaceRead:
		return "чтение рабочей папки работы и запуск команд оболочки, которые в неё не пишут", true
	case capabilityWorkspaceWrite:
		return "чтение и запись рабочей папки работы и запуск команд оболочки в ней (включает чтение)", true
	}
	parts := strings.Split(name, ":")
	if len(parts) != 3 || parts[0] != "mcp" || !slices.Contains(mcpCatalog()[parts[1]], parts[2]) {
		return UnknownDescription, false
	}
	if parts[1] != MCPServerDevOps {
		return UnknownDescription, false
	}
	d, ok := toolDescriptions()[parts[2]]
	if !ok {
		return UnknownDescription, false
	}
	return d, true
}
