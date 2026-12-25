package hostfiles

// ValidID reports whether id is a canonical lowercase UUID text (8-4-4-4-12 hex digits). Only such an id becomes a path
// component of the store; upper case is refused so that a case-insensitive filesystem cannot give one file two names.
func ValidID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

func checkID(id string) error {
	if !ValidID(id) {
		return refuse(ReasonInvalidID, "a file id is a lowercase UUID")
	}
	return nil
}
