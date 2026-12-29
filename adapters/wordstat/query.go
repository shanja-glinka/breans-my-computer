package wordstat

import (
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Query is a validated request for one operation, with dates in UTC.
type Query struct {
	operation string
	body      request
}

type request struct {
	Phrase     string    `json:"phrase"`
	NumPhrases int       `json:"numPhrases,string,omitempty"`
	Regions    []string  `json:"regions,omitempty"`
	Region     string    `json:"region,omitempty"`
	Period     string    `json:"period,omitempty"`
	From       time.Time `json:"fromDate,omitzero"`
	To         time.Time `json:"toDate,omitzero"`
	FolderID   string    `json:"folderId,omitempty"`
}

// Parse checks the command before any quota is spent. The date range ends
// with the last completed day, Sunday or last day of the month.
func Parse(args []string, now time.Time) (Query, error) {
	if len(args) < 2 || !validPhrase(args[1]) {
		return Query{}, errors.New("use a single nonempty phrase of up to 400 characters without control characters")
	}
	r := request{Phrase: strings.TrimSpace(args[1])}
	if args[0] == "regions" && len(args) == 2 {
		r.Region = "REGION_ALL"
		return Query{"regions", r}, nil
	}
	if len(args) != 4 || (args[0] != "top" && args[0] != "trend") {
		return Query{}, errors.New("use demand top PHRASE REGION COUNT, trend PHRASE REGION PERIOD or regions PHRASE")
	}
	if args[2] != "all" {
		if !positiveID(args[2]) {
			return Query{}, errors.New("use a positive Yandex region ID or all")
		}
		r.Regions = []string{args[2]}
	}
	if args[0] == "top" {
		n, err := strconv.Atoi(args[3])
		if err != nil || n < 1 || n > 2000 {
			return Query{}, errors.New("use a count between 1 and 2000")
		}
		r.NumPhrases = n
		return Query{"topRequests", r}, nil
	}
	today := now.UTC().Truncate(24 * time.Hour)
	switch args[3] {
	case "day":
		r.Period, r.From, r.To = "PERIOD_DAILY", today.AddDate(0, 0, -30), today.AddDate(0, 0, -1)
	case "week":
		monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
		r.Period, r.From, r.To = "PERIOD_WEEKLY", monday.AddDate(0, 0, -12*7), monday.AddDate(0, 0, -1)
	case "month":
		first := today.AddDate(0, 0, 1-today.Day())
		r.Period, r.From, r.To = "PERIOD_MONTHLY", first.AddDate(0, -12, 0), first.AddDate(0, 0, -1)
	default:
		return Query{}, errors.New("use day, week or month")
	}
	return Query{"dynamics", r}, nil
}

func validPhrase(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 400 && !strings.ContainsFunc(s, unicode.IsControl)
}

func positiveID(s string) bool {
	id, err := strconv.ParseUint(s, 10, 64)
	return err == nil && id > 0
}

// Region returns the requested region ID or all for an unfiltered query.
func (q Query) Region() string {
	if len(q.body.Regions) != 0 {
		return q.body.Regions[0]
	}
	return "all"
}

// DateRange returns the inclusive dates for a trend, or two zero times
// for rolling statistics whose cutoff date is not reported by the API.
func (q Query) DateRange() (from, to time.Time) { return q.body.From, q.body.To }

// LastPeriod returns the expected start date of the last complete bucket.
func (q Query) LastPeriod() time.Time {
	end := q.body.To
	switch q.body.Period {
	case "PERIOD_WEEKLY":
		return end.AddDate(0, 0, -6)
	case "PERIOD_MONTHLY":
		return end.AddDate(0, 0, 1-end.Day())
	}
	return end
}
