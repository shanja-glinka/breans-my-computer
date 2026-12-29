package worksessionv1

// ValidVariableNames checks the complete set requested by one command.
func ValidVariableNames(names []string) bool {
	if len(names) == 0 || len(names) > 16 {
		return false
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !ValidVariableName(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}
