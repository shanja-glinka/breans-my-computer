package workbridgev1

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// Decode reads one bounded V1 machine message. It rejects duplicate or
// unknown members, malformed UTF-8, trailing data and non-JSON whitespace.
func Decode(r io.Reader, dst workleasev1.Message) error {
	raw, err := io.ReadAll(io.LimitReader(r, workleasev1.MaxWireBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > workleasev1.MaxWireBytes {
		return workleasev1.ErrInvalid
	}
	raw = bytes.Trim(raw, " \t\r\n")
	if len(raw) == 0 || raw[0] != '{' {
		return workleasev1.ErrInvalid
	}
	if err := jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true)); err != nil {
		return workleasev1.ErrInvalid
	}
	if !roundTrips(raw, dst) {
		return workleasev1.ErrInvalid
	}
	if err := wire.CheckVersion(dst.ContractVersion()); err != nil {
		return err
	}
	return dst.Validate()
}

// roundTrips reports whether the decoded message encodes back to the received document (phase 5-K F5K-01). Every received member must
// come back with the same value, which rejects a null where the contract has a value and an unknown member that a nested decoder of
// an embedded DTO ignored. Every member the encoder writes must have been received, which rejects a required member the sender left
// out (it would otherwise decode as its zero value); every F5 sender encodes with the same types, so it writes them all. A member the contract may omit
// or set to null keeps that form, because the encoder of the same type writes it the same way.
func roundTrips(raw []byte, dst workleasev1.Message) bool {
	// The senders encode with encoding/json; its omitempty drops zero numbers and false, which the v2 encoder keeps.
	back, err := json.Marshal(dst)
	if err != nil {
		return false
	}
	var got, want any
	if jsonv2.Unmarshal(back, &got) != nil || jsonv2.Unmarshal(raw, &want) != nil {
		return false
	}
	return sameDocument(want, got)
}

func sameDocument(received, encoded any) bool {
	switch r := received.(type) {
	case map[string]any:
		e, ok := encoded.(map[string]any)
		if !ok {
			return false
		}
		for name, value := range r {
			back, found := e[name]
			if !found || !sameDocument(value, back) {
				return false
			}
		}
		for name := range e {
			if _, found := r[name]; !found {
				return false
			}
		}
		return true
	case []any:
		e, ok := encoded.([]any)
		if !ok || len(e) != len(r) {
			return false
		}
		for i := range r {
			if !sameDocument(r[i], e[i]) {
				return false
			}
		}
		return true
	default:
		return received == encoded
	}
}
