package hostfiles

import (
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// foldKey is the form in which names are compared: canonical decomposition (NFD) and full Unicode case folding, applied
// to both sides. The filesystems of the supported hosts treat names that differ only in normalization form or in case as one
// object (APFS is normalization- and case-insensitive by default), so a comparison by bytes or by ToLower can be bypassed with
// "cafe\u0301" for a protected "café". A new Caser is made per call: casers are not safe for concurrent use.
func foldKey(s string) string {
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(s)))
}

// Filter is the export policy: names an agent may not name as an attachment source. It is applied to EVERY component of
// a path, whichever root the path is under, with names compared after Unicode normalization and case folding (foldKey). The built-in part is `.git` and the secret-looking
// names (.env*, *.pem, *.key, id_rsa*, *.p12, auth.json, credentials*, .npmrc, .netrc); the profile of the turn adds its
// protected names. A filter stops an accident, not an intent: an agent can copy any content it can read into a file it
// creates (the residual risk recorded in the design).
type Filter struct {
	// Names are protected component names, refused at any depth (for example the base names of the profile's DenyPaths and
	// ReadOnly entries).
	Names []string
	// Paths are protected paths relative to the root, slash separated; the path itself and everything under it is refused.
	Paths []string
}

// Check refuses a path whose components (already split, without empty and "." parts) hit the policy.
func (f Filter) Check(components []string) error {
	lower := make([]string, len(components))
	for i, c := range components {
		lower[i] = foldKey(c)
	}
	for i, c := range lower {
		if builtinRefused(c) || f.hasName(c) {
			return refuse(ReasonRefusedName, "%q is not exported", components[i])
		}
	}
	for _, p := range f.Paths {
		parts := splitSlash(foldKey(p))
		if len(parts) == 0 || len(parts) > len(lower) {
			continue
		}
		match := true
		for i, part := range parts {
			if lower[i] != part {
				match = false
				break
			}
		}
		if match {
			return refuse(ReasonRefusedName, "%q is not exported", strings.Join(components[:len(parts)], "/"))
		}
	}
	return nil
}

func (f Filter) hasName(lower string) bool {
	for _, n := range f.Names {
		if n != "" && foldKey(n) == lower {
			return true
		}
	}
	return false
}

// builtinRefused is the fixed part of the policy for one lower-cased component.
func builtinRefused(c string) bool {
	switch {
	case c == ".git", c == "auth.json", c == ".npmrc", c == ".netrc":
		return true
	case strings.HasPrefix(c, ".env"), strings.HasPrefix(c, "id_rsa"), strings.HasPrefix(c, "credentials"):
		return true
	case strings.HasSuffix(c, ".pem"), strings.HasSuffix(c, ".key"), strings.HasSuffix(c, ".p12"):
		return true
	}
	return false
}

func splitSlash(p string) []string {
	var out []string
	for part := range strings.SplitSeq(p, "/") {
		if part != "" && part != "." {
			out = append(out, part)
		}
	}
	return out
}

// splitRel splits a path relative to a pinned root into components. An absolute path, a ".." component and an empty
// path are refused as outside the root; empty and "." components are dropped.
func splitRel(rel string) ([]string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return nil, refuse(ReasonOutsideRoot, "the path is empty or invalid")
	}
	if strings.HasPrefix(rel, "/") {
		return nil, refuse(ReasonOutsideRoot, "an absolute path is not inside the root")
	}
	var out []string
	for part := range strings.SplitSeq(rel, "/") {
		switch part {
		case "", ".":
		case "..":
			return nil, refuse(ReasonOutsideRoot, "a \"..\" component leaves the root")
		default:
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return nil, refuse(ReasonNotRegularFile, "the path names the root itself")
	}
	return out, nil
}
