package loopv1

import (
	"encoding/json"
	"math/big"
	"strings"
)

func normalizeSchemaNumbers(value any) (any, error) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			normalized, err := normalizeSchemaNumbers(child)
			if err != nil {
				return nil, err
			}
			typed[key] = normalized
		}
	case []any:
		for i, child := range typed {
			normalized, err := normalizeSchemaNumbers(child)
			if err != nil {
				return nil, err
			}
			typed[i] = normalized
		}
	case json.Number:
		return canonicalSchemaNumber(string(typed))
	}
	return value, nil
}

// canonicalSchemaNumber encodes an exact decimal coefficient and exponent
// without expanding large exponents or rounding the coefficient.
func canonicalSchemaNumber(raw string) (json.Number, error) {
	var exponent big.Int
	mantissa := raw
	if at := strings.IndexAny(raw, "eE"); at >= 0 {
		mantissa = raw[:at]
		if _, ok := exponent.SetString(raw[at+1:], 10); !ok {
			return "", ErrInvalid
		}
	}
	mantissa, negative := strings.CutPrefix(mantissa, "-")
	integer, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(integer+fraction, "0")
	if digits == "" {
		return "0", nil
	}
	coefficient := strings.TrimRight(digits, "0")
	exponent.Add(&exponent, big.NewInt(int64(len(digits)-len(coefficient)-len(fraction))))
	if negative {
		coefficient = "-" + coefficient
	}
	if exponent.Sign() == 0 {
		return json.Number(coefficient), nil
	}
	return json.Number(coefficient + "e" + exponent.String()), nil
}
