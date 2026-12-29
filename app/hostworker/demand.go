package hostworker

import (
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
)

const privateDemandRefused = "This request may have read private files. Ask the owner for a separate Wordstat request with public phrases."

// variableRoleArgs is used only after the frozen template was validated.
// The general variables tool continues to reject all workcore commands.
func variableRoleArgs(argv, names []string) (loopv1.VariableArgs, error) {
	args := loopv1.VariableArgs{Op: "run", Argv: argv, Names: names}
	if len(argv) >= 3 && argv[0] == "workcore" && argv[1] == "demand" {
		if !clisupport.DemandOperation(argv[2]) || (argv[2] == "regions" && len(argv) != 4) || (argv[2] != "regions" && len(argv) != 6) ||
			!clisupport.DemandVariables(names) {
			return loopv1.VariableArgs{}, loopv1.ErrInvalid
		}
		return args, nil
	}
	raw, _ := json.Marshal(args)
	return loopv1.DecodeVariableArgs(raw)
}

func demandNames(registry VariableRegistry) ([]string, error) {
	return variables.DemandNames(registry)
}
