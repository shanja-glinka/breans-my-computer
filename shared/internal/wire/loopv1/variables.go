package loopv1

import (
	"bytes"
	"encoding/json"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

const (
	// ToolVariables lists registry metadata or asks the personal computer to run a command.
	ToolVariables = "variables"
	// CapabilityVariables identifies hosts that implement the local registry tool.
	CapabilityVariables = "assistant_variables_v1"
	// VariablePermit is the positive receipt of a new, immediate command.
	VariablePermit = "variable_permit"
	// VariablePrompt asks the host to retain the binding of an unanswered question.
	VariablePrompt = "variable_prompt"
	// VariableConfirmed binds the decision to the exact command the owner saw.
	VariableConfirmed = "variable_confirmed"
)

// VariableArgs is the whole public request. A directory, environment or value is never an input.
type VariableArgs struct {
	Op    string   `json:"op"`
	Argv  []string `json:"argv,omitempty"`
	Names []string `json:"names,omitempty"`
}

// DecodeVariableArgs admits only the two closed forms shown to the model.
func DecodeVariableArgs(raw json.RawMessage) (VariableArgs, error) {
	var args VariableArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > MaxArgumentsBytes || !utf8.Valid(raw) || !json.Valid(raw) || dec.Decode(&args) != nil {
		return VariableArgs{}, ErrInvalid
	}
	if args.Op == "list" && args.Argv == nil && args.Names == nil {
		return args, nil
	}
	if args.Op != "run" || !ws1.ValidVariableNames(args.Names) || len(args.Argv) == 0 || len(args.Argv) > 128 || strings.TrimSpace(args.Argv[0]) == "" || path.Base(args.Argv[0]) == "workcore" {
		return VariableArgs{}, ErrInvalid
	}
	for _, word := range args.Argv {
		if strings.IndexFunc(word, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) >= 0 {
			return VariableArgs{}, ErrInvalid
		}
	}
	return args, nil
}
