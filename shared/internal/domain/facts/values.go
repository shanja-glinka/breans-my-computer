package facts

import (
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// valuePattern puts dates before years and whole addresses before any numbers in them.
var valuePattern = regexp.MustCompile(`(?i)` +
	`(?:https?://[^\s<>"«»]+|[\pL\d._%+\-]+@[\pL\d.-]+\.[\pL]{2,}|(?:[\pL\d-]+\.)+[\pL]{2,}(?:/[^\s<>"«»]*)?)` +
	`|(?:\d{4}-\d\d?-\d\d?|\d\d?[./-]\d\d?[./-]\d{4}|\d\d?\s+(?:января|февраля|марта|апреля|мая|июня|июля|августа|сентября|октября|ноября|декабря)\s+\d{4})` +
	`|(?:статья|статьи|статье|статью|ст\.|article|art\.|§)\s*\d+(?:\.\d+)*|(?:№\s*)?\d+[-–‑]фз|№\s*\d+` +
	`|(?:[$€₽£]\s*\d+(?:[ ,.]\d+)*|\d+(?:[ ,.]\d+)*\s*(?:%|процент[а-я]*|percent|(?:(?:тыс\.?|млн|миллион[а-я]*|million|млрд|миллиард[а-я]*|billion)\s*)?(?:₽|руб[а-я]*|р\.|rub|usd|eur|[$€£]|доллар[а-я]*|евро)|тыс\.?|млн|миллион[а-я]*|million|млрд|миллиард[а-я]*|billion))` +
	`|\b(?:19|20)\d\d\b`)

var (
	dateParts = regexp.MustCompile(`^(\d{1,4})[./ -](\d{1,2}|[а-я]+)[./ -](\d{1,4})$`)
	amount    = regexp.MustCompile(`\d+(?:[ ,.]\d+)*`)
	groups    = regexp.MustCompile(`^\d{1,3}(?:,\d{3})+$`)
	article   = regexp.MustCompile(`^(?:статья|статьи|статье|статью|ст\.|article|art\.|§)\s*`)
)

var bareAddress = regexp.MustCompile(`(?i)^(?:[\pL\d-]+\.)+[\pL]{2,}(?:/.*)?$`)

// keepValue excludes file names, unregistered zones and non-HTTPS links from address checks.
func keepValue(raw string) bool {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		return err == nil && u.Scheme == "https" && u.Hostname() != ""
	}
	if strings.Contains(raw, "@") || !bareAddress.MatchString(raw) {
		return true
	}
	host, _, path := strings.Cut(raw, "/")
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return false
	}
	zone := ascii[strings.LastIndexByte(ascii, '.')+1:]
	if !path && strings.Count(host, ".") == 1 {
		switch zone {
		case "md", "js", "ts", "json", "xlsx", "zip", "mov", "py", "sh", "pl", "rs", "java":
			return false
		}
	}
	_, known := publicsuffix.PublicSuffix(zone)
	return known
}

func valueKey(raw string) string {
	s := strings.ToLower(raw)
	if strings.Contains(s, "://") || strings.Contains(s, "@") || bareAddress.MatchString(s) {
		return raw
	}
	if parts := dateParts.FindStringSubmatch(s); parts != nil {
		d, m, y := parts[1], parts[2], parts[3]
		if len(d) == 4 {
			d, y = y, d
		}
		for i, name := range strings.Fields("января февраля марта апреля мая июня июля августа сентября октября ноября декабря") {
			if name == m {
				m = time.Month(i + 1).String()
				break
			}
		}
		for _, layout := range []string{"2 1 2006", "2 January 2006"} {
			if day, err := time.Parse(layout, d+" "+m+" "+y); err == nil {
				return day.Format(time.DateOnly)
			}
		}
		return s
	}
	if article.MatchString(s) {
		return "article:" + article.ReplaceAllString(s, "")
	}
	if strings.HasPrefix(s, "№") || strings.HasSuffix(s, "фз") {
		return "law:" + amount.FindString(s)
	}
	num := amount.FindString(s)
	if num == "" || num == s {
		return s
	}
	unit := strings.TrimSpace(strings.Replace(s, num, "", 1))
	factor := int64(1)
	for _, scale := range []struct {
		prefix string
		factor int64
	}{
		{"тыс", 1000}, {"млн", 1e6}, {"миллион", 1e6}, {"million", 1e6}, {"млрд", 1e9}, {"миллиард", 1e9}, {"billion", 1e9},
	} {
		if strings.HasPrefix(unit, scale.prefix) {
			factor = scale.factor
			break
		}
	}
	kind := "rub"
	switch {
	case unit == "%" || strings.HasPrefix(unit, "процент") || unit == "percent":
		kind = "%"
	case strings.Contains(unit, "$") || strings.Contains(unit, "доллар") || strings.Contains(unit, "usd"):
		kind = "usd"
	case strings.Contains(unit, "€") || strings.Contains(unit, "евро") || strings.Contains(unit, "eur"):
		kind = "eur"
	case strings.Contains(unit, "£"):
		kind = "gbp"
	case factor == 1 && !strings.HasPrefix(unit, "руб") && unit != "р." && unit != "₽" && unit != "rub":
		return raw
	}
	num = strings.ReplaceAll(num, " ", "")
	if groups.MatchString(num) {
		num = strings.ReplaceAll(num, ",", "")
	}
	n, ok := new(big.Rat).SetString(strings.ReplaceAll(num, ",", "."))
	if !ok {
		return raw
	}
	return kind + ":" + n.Mul(n, big.NewRat(factor, 1)).RatString()
}

func values(s string, add func(string, string)) {
	s = strings.NewReplacer("\u00a0", " ", "\u202f", " ").Replace(s)
	for _, raw := range valuePattern.FindAllString(s, -1) {
		raw = strings.TrimRight(raw, ",;:!?)]}")
		if !strings.HasSuffix(raw, "р.") {
			raw = strings.TrimSuffix(raw, ".")
		}
		if keepValue(raw) {
			add(valueKey(raw), raw)
		}
	}
}

func missing(texts []string, allowed string) []string {
	seen := map[string]bool{}
	values(allowed, func(key, _ string) { seen[key] = true })
	var out []string
	for _, text := range texts {
		values(text, func(key, raw string) {
			if !seen[key] {
				out = append(out, raw)
				seen[key] = true
			}
		})
	}
	return out
}

// missingSource accepts a title only for the period and article of a quoted claim.
func missingSource(f Fact) []string {
	var evidence strings.Builder
	for _, s := range f.Sources {
		evidence.WriteString("\n" + s.Quote)
		for _, passage := range []string{s.Title, s.Quote} {
			values(passage, func(key, raw string) {
				if strings.HasPrefix(key, "article:") || year.MatchString(key) {
					evidence.WriteString("\n" + raw)
				}
				if day, err := time.Parse(time.DateOnly, key); err == nil {
					evidence.WriteString("\n" + raw + "\n" + day.Format("2006"))
				}
			})
		}
	}
	return missing([]string{f.Claim}, evidence.String())
}

var year = regexp.MustCompile(`^(?:19|20)\d\d$`)

// MissingProof names the missing parts of claims whose rejection blocked an instruction.
func MissingProof(list []Fact, rejected []string) []string {
	var out []string
	for _, f := range list {
		if f.Basis != Assumption || len(f.Sources) == 0 {
			continue
		}
		remaining := missing(rejected, f.Claim)
		if len(remaining) < len(rejected) {
			if absent := missingSource(f); len(absent) > 0 {
				out = append(out, absent...)
				rejected = remaining
			}
		}
	}
	return append(out, rejected...)
}

// Unproven returns distinct unsupported values in reading order, preserving their spelling.
func Unproven(texts []string, confirmed []Fact, allowed string, today time.Time) []string {
	var b strings.Builder
	b.WriteString(allowed)
	if !today.IsZero() {
		b.WriteString("\n" + today.Format(time.DateOnly))
	}
	for _, f := range confirmed {
		switch f.Basis {
		case SourceBasis, Owner, Run, Material:
			b.WriteString("\n" + f.Claim)
		default:
			continue
		}
		for _, s := range f.Sources {
			b.WriteString("\n" + s.URL + "\n" + s.ReadAt.Format(time.DateOnly))
		}
	}
	return missing(texts, b.String())
}
