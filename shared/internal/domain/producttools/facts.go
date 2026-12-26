package producttools

import (
	"strings"
	"time"
	"unicode/utf8"
)

// FactsPolicy names the tool policy of a turn whose author writes on proven facts (D-261): it has no product catalogue, and next to
// [OpRichCheck] it has [OpReadPage] and [OpCite], with the public search of its provider when there is one. It is a policy of the
// dispatch envelope next to [RichCheckPolicy]; no read of the product ever reaches an origin under it.
const FactsPolicy = "facts-v1"

// FactsFeature is the executor feature a host announces when it serves [FactsPolicy]. A host that does not announce it is handed
// [RichCheckPolicy] instead, so the turn runs without the web and its result carries no [FactsReport]. It is no capability a grant or a
// role can name.
const FactsFeature = "facts_v1"

// OpReadPage is the name of the tool that opens one public page and gives its text as data. The host answers it itself, so it is not an
// operation of [Call].
const OpReadPage = "read_page"

// OpCite is the name of the tool that proves a quote stands on a page the turn has opened and gives the number of the source. It is not
// an operation of [Call] either.
const OpCite = "cite"

// Limits of one turn under [FactsPolicy].
const (
	// MaxPagesPerTurn bounds the pages the turn opens; a page read again comes from the memory of the turn.
	MaxPagesPerTurn = 12
	// MaxPageCalls bounds the calls of [OpReadPage] and [OpCite] together.
	MaxPageCalls = 40
	// MaxPageReply bounds the bytes of page text in one answer.
	MaxPageReply = 16 << 10
	// MaxSources bounds the sources of one [FactsReport].
	MaxSources = 24
	// MinQuoteRunes is the shortest quote that proves anything.
	MinQuoteRunes = 12
	// MaxQuoteRunes is the longest quote of one source.
	MaxQuoteRunes = 600
)

// WebSearchAndPages and WebPagesOnly are the values of [FactsReport.Web].
const (
	// WebSearchAndPages means the turn could search the public web and open pages.
	WebSearchAndPages = "search"
	// WebPagesOnly means the turn could only open a page whose address it had.
	WebPagesOnly = "pages"
)

// PageSource is one quote the host found on a page it opened itself. The address, the title, the quote and the time are written by the
// host; the model only names the source by its ID.
type PageSource struct {
	ID     string    `json:"id"`
	URL    string    `json:"url"`
	Title  string    `json:"title"`
	Quote  string    `json:"quote"`
	ReadAt time.Time `json:"readAt"`
}

// FactsReport is what the host tells of the web work of one turn under [FactsPolicy]. A result without a report comes from a host that
// does not serve the policy.
type FactsReport struct {
	// Web is [WebSearchAndPages] or [WebPagesOnly].
	Web string `json:"web"`
	// Foreign is set when the turn opened a page or searched, so text of strangers was in front of the model.
	Foreign bool `json:"foreign"`
	// Sources are the proven quotes in the order the turn cited them.
	Sources []PageSource `json:"sources"`
}

// Valid reports whether the report keeps the contract of the host: a known kind of web access, at most [MaxSources] sources, and for each
// its own ID, an https address, the time of reading and a quote of at most [MaxQuoteRunes]. The report comes from a person's computer and
// its addresses are shown as links, so the reader checks it before use.
func (r FactsReport) Valid() bool {
	if r.Web != WebSearchAndPages && r.Web != WebPagesOnly || len(r.Sources) > MaxSources {
		return false
	}
	seen := make(map[string]bool, len(r.Sources))
	for _, s := range r.Sources {
		if s.ID == "" || seen[s.ID] || !strings.HasPrefix(s.URL, "https://") || s.ReadAt.IsZero() || s.Quote == "" || utf8.RuneCountInString(s.Quote) > MaxQuoteRunes {
			return false
		}
		seen[s.ID] = true
	}
	return true
}
