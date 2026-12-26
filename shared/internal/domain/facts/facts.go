// Package facts checks the evidence an author names against records supplied by the host and the owner.
package facts

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// Basis says who supplied the evidence of a claim.
type Basis string

const (
	// SourceBasis names a quote verified by the host.
	SourceBasis Basis = "source"
	// Owner names the person's own words.
	Owner Basis = "owner"
	// Run names an observation in a recorded check.
	Run Basis = "run"
	// Material names a passage in a file or message selected for this order.
	Material Basis = "material"
	// Assumption marks a claim that must stay out of an instruction.
	Assumption Basis = "assumption"
)

// Source records the exact passage the computer found.
type Source struct {
	URL    string    `json:"url"`
	Title  string    `json:"title"`
	Quote  string    `json:"quote"`
	ReadAt time.Time `json:"readAt"`
}

// Fact is a claim with the grounds the service could establish.
type Fact struct {
	Claim        string   `json:"claim"`
	Basis        Basis    `json:"basis"`
	Sources      []Source `json:"sources,omitempty"`
	Words        string   `json:"words,omitempty"`
	MaterialName string   `json:"materialName,omitempty"`
}

// Raw is the claim supplied by the model, with references instead of trusted sources.
type Raw struct {
	Claim string   `json:"claim"`
	Basis string   `json:"basis"`
	Proof []string `json:"proof"`
	Words string   `json:"words"`
}

// Excerpt identifies a selected text by its server-assigned position in the order.
type Excerpt struct {
	Name, Text string
}

// Grounds holds the available evidence at the time of the request.
type Grounds struct {
	Page                 []producttools.PageSource
	Standing             []Fact
	Materials            map[string]Excerpt
	OwnerWords, RunWords string
	Today                time.Time
}

// PageSource validates a host reference before either attempt can use it.
func PageSource(p producttools.PageSource) (Source, bool) {
	u, err := url.Parse(p.URL)
	n := utf8.RuneCountInString(p.Quote)
	if !strings.HasPrefix(p.ID, "s") || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || p.ReadAt.IsZero() || strings.TrimSpace(p.Quote) == "" ||
		strings.ContainsRune(p.Title, 0) || strings.ContainsRune(p.Quote, 0) || n < producttools.MinQuoteRunes || n > producttools.MaxQuoteRunes {
		return Source{}, false
	}
	return Source{p.URL, p.Title, p.Quote, p.ReadAt}, true
}

// Resolve binds references to evidence and keeps unresolved claims visible as assumptions.
func Resolve(raw []Raw, g Grounds) []Fact {
	refs := make(map[string]Fact)
	for i, f := range g.Standing {
		refs[fmt.Sprintf("f%d", i+1)] = f
	}
	for _, p := range g.Page {
		if source, ok := PageSource(p); ok {
			refs[p.ID] = Fact{Basis: SourceBasis, Sources: []Source{source}}
		}
	}
	var out []Fact
	for _, r := range raw {
		claim := strings.TrimSpace(r.Claim)
		if claim == "" || utf8.RuneCountInString(claim) > 300 || strings.ContainsRune(claim, 0) {
			continue
		}
		f := Fact{Claim: claim, Basis: Assumption}
		basis := Basis(r.Basis)
		known := true
		words := strings.TrimSpace(r.Words)
		var record Excerpt
		for _, id := range r.Proof {
			if basis == Material && len(r.Proof) == 1 {
				if m, ok := g.Materials[id]; ok {
					record = m
					continue
				}
			}
			ref, ok := refs[id]
			if !ok || (basis != Assumption && ref.Basis != basis) {
				known = false
				continue
			}
			switch {
			case ref.Basis == SourceBasis:
				for _, s := range ref.Sources {
					if len(f.Sources) < 2 && !slices.Contains(f.Sources, s) {
						f.Sources = append(f.Sources, s)
					}
				}
			case ref.Claim == claim && len(r.Proof) == 1 && (words == "" || words == ref.Words):
				record = Excerpt{Name: ref.MaterialName, Text: ref.Words}
				words = ref.Words
			default:
				known = false
			}
		}
		switch basis {
		case SourceBasis:
			if known && len(f.Sources) > 0 && len(missingSource(f)) == 0 {
				f.Basis = basis
			}
		case Owner, Run, Material:
			if len(r.Proof) == 0 {
				switch basis {
				case Owner:
					record.Text = g.OwnerWords
				case Run:
					record.Text = g.RunWords
				}
			}
			if known && words != "" && utf8.RuneCountInString(words) <= 600 &&
				strings.Contains(record.Text, words) && len(missing([]string{claim}, words)) == 0 &&
				len(missing([]string{claim}, record.Text)) == 0 {
				f.Basis, f.Words = basis, words
				if basis == Material {
					f.MaterialName = record.Name
				}
			}
		}
		out = append(out, f)
		if len(out) == 16 {
			break
		}
	}
	return out
}

var placeholder = regexp.MustCompile(`\{[a-z][a-z0-9_]*\}`)

// OwnerCommand checks complete fixed words of a command, including the fixed parts of arguments with placeholders.
func OwnerCommand(command, ownerWords string) bool {
	argv, fault := clisupport.CommandArgv(command)
	if fault != clisupport.CommandReadable || len(argv) == 0 || placeholder.MatchString(argv[0]) {
		return false
	}
	for _, word := range argv {
		for _, fixed := range placeholder.Split(word, -1) {
			if fixed == "" {
				continue
			}
			pattern := `(?:^|[\s\x60"'«(])` + regexp.QuoteMeta(fixed) + `(?:$|[\s\x60"'»,){]|\.(?:\s|$))`
			if !regexp.MustCompile(pattern).MatchString(ownerWords) {
				return false
			}
		}
	}
	return true
}

// Public returns only page evidence, stripping private words even from malformed stored data.
func Public(all []Fact) []Fact {
	out := []Fact{}
	for _, f := range all {
		if f.Basis == SourceBasis && len(f.Sources) > 0 {
			f.Words, f.MaterialName = "", ""
			out = append(out, f)
		}
	}
	return out
}
