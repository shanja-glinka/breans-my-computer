package fakecli

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// cooperatorOutput is the answer of a turn of the pool-setup cooperator (IMPL-067 slice 9C-1): a reply, and optionally a
// proposed instruction with its obligations. The scheme of cooperation (IMPL-070 B1) is a field of the answer that the fake
// never proposes: it is always null, which the real schema requires to be present. The roles (since turn-v7) are an empty list, which the schema requires too: the cooperator makes no roles. The team (turn-v5, D-176) is null too, with one
// exception (D-174 item 3): for a draft that has a team and no description the fake answers with that same team and a
// description, so the local stand shows what the cooperator writes; it assembles no pool.
type cooperatorOutput struct {
	Reply       string                 `json:"reply"`
	Text        string                 `json:"text"`
	Obligations []cooperatorObligation `json:"obligations"`
	Scheme      *struct{}              `json:"scheme"`
	// Choices is an empty list: the real schema requires the field (D-131), so the fake never leaves it out (review 1, finding 12).
	Choices []struct{}      `json:"choices"`
	Team    *cooperatorTeam `json:"team"`
	// Roles is an empty list: the cooperator makes no role, and the real schema requires the field.
	Roles []struct{} `json:"roles"`
}

// cooperatorTeam is the team of an answer: the team of the draft as the prompt shows it, with the description the fake wrote.
type cooperatorTeam struct {
	Name             string                 `json:"name"`
	AvatarTheme      *string                `json:"avatarTheme"`
	Description      string                 `json:"description"`
	Members          []cooperatorTeamMember `json:"members"`
	RepresentativeID string                 `json:"representativeId"`
}

type cooperatorTeamMember struct {
	AgentID     string               `json:"agentId"`
	Roles       []cooperatorTeamRole `json:"roles"`
	DefaultRole string               `json:"defaultRole"`
}

type cooperatorTeamRole struct {
	Key    string   `json:"key"`
	Skills []string `json:"skills"`
}

type cooperatorObligation struct {
	Text    string `json:"text"`
	AgentID string `json:"agentId"`
	RoleKey string `json:"roleKey"`
}

// isCooperatorSchema recognises the schema of the cooperator: reply, text and obligations together. It is tested before
// the plain reply schema, which only needs a reply property.
func isCooperatorSchema(props map[string]json.RawMessage) bool {
	return has(props, "reply") && has(props, "text") && has(props, "obligations")
}

var (
	cooperatorAgentRe = regexp.MustCompile(`(?m)^- agent ([0-9a-f-]{36})`)
	cooperatorRoleRe  = regexp.MustCompile(`(?m)^\s+role ([a-z][a-z0-9_-]*)`)
	// cooperatorRoleLineRe reads a role line of the composition with the skills chosen for it; cooperatorRepresentativeRe the representative.
	cooperatorRoleLineRe       = regexp.MustCompile(`^\s+role ([a-z][a-z0-9_-]*) .*выбранные умения: (.*)$`)
	cooperatorRepresentativeRe = regexp.MustCompile(`(?m)^Представитель: ([0-9a-f-]{36})`)
	cooperatorNameRe           = regexp.MustCompile(`(?m)^Название пула: «(.*)»\.$`)
)

// fakeDescription is the description the fake writes for a pool without one.
const fakeDescription = "Команда выполняет работу пула по ролям своих участников."

// describedTeam answers a turn of a draft that has a team and no description (the prompt says "Pool description: not selected.")
// with that very team and a description. It reads the roles of the composition and never guesses: a member with more than one
// role (the default role is not in the prompt) or a team without a representative is left alone, so the fake never changes
// the team of a draft.
func describedTeam(prompt string) *cooperatorTeam {
	if !strings.Contains(prompt, "\nОписание пула: не выбран.\n") {
		return nil
	}
	team := prompt
	if i := strings.Index(team, "Кандидаты в состав"); i >= 0 {
		team = team[:i]
	}
	rep := cooperatorRepresentativeRe.FindStringSubmatch(team)
	if rep == nil {
		return nil
	}
	out := &cooperatorTeam{Description: fakeDescription, RepresentativeID: rep[1], Members: []cooperatorTeamMember{}}
	// The name of the draft is kept: a team without a name is refused when the draft has none, and the fake changes nothing.
	if name := cooperatorNameRe.FindStringSubmatch(team); name != nil {
		out.Name = name[1]
	}
	for line := range strings.SplitSeq(team, "\n") {
		if m := cooperatorAgentRe.FindStringSubmatch(line); m != nil {
			out.Members = append(out.Members, cooperatorTeamMember{AgentID: m[1], Roles: []cooperatorTeamRole{}})
			continue
		}
		role := cooperatorRoleLineRe.FindStringSubmatch(line)
		if role == nil {
			continue
		}
		if len(out.Members) == 0 {
			return nil
		}
		skills := []string{}
		if chosen := strings.TrimSpace(role[2]); chosen != "нет" && chosen != "неизвестны" && chosen != "" {
			for s := range strings.SplitSeq(chosen, ",") {
				skills = append(skills, strings.TrimSpace(s))
			}
		}
		last := &out.Members[len(out.Members)-1]
		last.Roles = append(last.Roles, cooperatorTeamRole{Key: role[1], Skills: skills})
		last.DefaultRole = role[1]
	}
	if len(out.Members) == 0 {
		return nil
	}
	for _, m := range out.Members {
		if len(m.Roles) != 1 {
			return nil
		}
	}
	return out
}

// buildCooperator answers a turn without a model. The reply names the last line of the conversation. When the prompt
// shows no instruction yet and the team has an agent with a role, it proposes one instruction that gives the first agent
// the duty of its first role, so the flow from a proposal to a check can be exercised; otherwise it proposes nothing. It
// reads the prompt Core writes ([poolsetup.ContextBuilder]) and never interprets the conversation (INV-08).
func buildCooperator(userPrompt string) cooperatorOutput {
	out := cooperatorOutput{Reply: "Ответ fake-кооператора: " + clip(lastConversationLine(userPrompt), 160), Obligations: []cooperatorObligation{}, Choices: []struct{}{}, Team: describedTeam(userPrompt), Roles: []struct{}{}}
	if !strings.Contains(userPrompt, "Инструкции пока нет.") {
		return out
	}
	// Only the team of the draft is read: the candidates after it (D-176) are agents the owner may include, not members.
	team := userPrompt
	if i := strings.Index(team, "Кандидаты в состав"); i >= 0 {
		team = team[:i]
	}
	agentMatch := cooperatorAgentRe.FindStringSubmatchIndex(team)
	if agentMatch == nil {
		return out
	}
	rest := team[agentMatch[1]:]
	roleMatch := cooperatorRoleRe.FindStringSubmatch(rest)
	if roleMatch == nil {
		return out
	}
	agentID := team[agentMatch[2]:agentMatch[3]]
	out.Text = "Каждый участник команды выполняет работу только в своей роли и передаёт результат представителю."
	out.Obligations = []cooperatorObligation{{Text: "Выполнять работу своей роли и передавать результат представителю.", AgentID: agentID, RoleKey: roleMatch[1]}}
	return out
}

// lastConversationLine returns the last non-empty line of the prompt, which is the newest message of the conversation.
func lastConversationLine(prompt string) string {
	lines := strings.Split(strings.TrimSpace(prompt), "\n")
	for _, raw := range slices.Backward(lines) {
		if line := strings.TrimSpace(raw); line != "" && !strings.HasPrefix(line, "(") {
			return line
		}
	}
	return ""
}
