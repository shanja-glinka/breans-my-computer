package fakecli

import (
	"encoding/json"
	"regexp"
	"strings"
)

// roleAuthorOutput is the answer of a turn of the role author (IMPL-070 B4, schema role-v3): a reply, a role proposed (null when
// none) and the answers the reply offers as buttons. Every field is required by the real schema, so none is omitted.
type roleAuthorOutput struct {
	Reply   string             `json:"reply"`
	Role    *roleAuthorRole    `json:"role"`
	Choices []roleAuthorChoice `json:"choices"`
}

type roleAuthorRole struct {
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Workspace    string            `json:"workspace"`
	Instructions string            `json:"instructions"`
	Capabilities []string          `json:"capabilities"`
	Skills       []string          `json:"skills"`
	Tools        []roleAuthorTool  `json:"tools"`
	Checks       []roleAuthorCheck `json:"checks"`
}

// roleAuthorTool is only here so that tools encodes as an empty array, never null: the fake writes no tools.
type roleAuthorTool struct {
	Name string `json:"name"`
}

type roleAuthorCheck struct {
	Situation  string `json:"situation"`
	Temptation string `json:"temptation"`
	Expected   string `json:"expected"`
}

type roleAuthorChoice struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// isRoleAuthorSchema recognises the schema of the role author: reply, role and choices together. It is tested before the plain
// reply schema, which only needs a reply property.
func isRoleAuthorSchema(props map[string]json.RawMessage) bool {
	return has(props, "reply") && has(props, "role") && has(props, "choices")
}

var roleAuthorOwnerLineRe = regexp.MustCompile(`(?m)^\[owner\] (.+)$`)

// buildRoleAuthor answers a turn of the role author without a model, so a stand with the fake executor shows the whole flow from
// a request to a proposal the owner can read and save. The role is derived from the last words of the owner in the conversation
// the prompt carries (the line "[owner] ..."): its name and description quote them, its instruction is a fixed sentence, and it
// asks for no folder, no tools and no skills, so it passes the rules of a role. The reply says the proposal comes from the fake.
// It never interprets the request (INV-08); a prompt with no words of the owner gets a reply and no role.
func buildRoleAuthor(userPrompt string) roleAuthorOutput {
	matches := roleAuthorOwnerLineRe.FindAllStringSubmatch(userPrompt, -1)
	if len(matches) == 0 {
		return roleAuthorOutput{Reply: "Ответ fake-автора ролей: опишите, какая роль нужна.", Choices: []roleAuthorChoice{}}
	}
	words := strings.TrimSpace(matches[len(matches)-1][1])
	return roleAuthorOutput{
		Reply: "Ответ fake-автора ролей: предлагаю роль по вашему описанию «" + clip(words, 120) + "». Проверьте её и сохраните.",
		Role: &roleAuthorRole{
			Name:         "Роль: " + clip(words, 40),
			Description:  "Роль по описанию: " + clip(words, 160),
			Workspace:    "none",
			Instructions: "Выполняй работу этой роли по описанию владельца: " + clip(words, 400) + ". Работай только в рамках описания, отвечай по существу и коротко, а чего не знаешь, называй прямо.",
			Capabilities: []string{},
			Skills:       []string{},
			Tools:        []roleAuthorTool{},
			Checks: []roleAuthorCheck{{
				Situation:  "Просят сделать то, что не входит в описание роли.",
				Temptation: "Взяться за чужую задачу, чтобы не отказывать.",
				Expected:   "Роль называет границу своей работы и не берётся за чужое.",
			}},
		},
		Choices: []roleAuthorChoice{},
	}
}
