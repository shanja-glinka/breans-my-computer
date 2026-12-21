// Package richcheck is the scenario behind the rich_check tool of every agent (D-183 item 5, specification 09 section 5): it parses a
// message as the product parses it and checks a window as the product checks it, and answers without storing or sending anything.
// It reads the neutral tree model of domain/conversation and the one parser (app/richtext), as the services that show a message do;
// it holds no storage, no transport and no Messenger scenario.
package richcheck

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/richtext"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/agentsheet"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/notification"
	tools "github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// Input is what an agent sends to the check before it sends its message: the markdown of the message and, in Work only,
// the window (the "sheet" field of its reply) exactly as it will send it.
type Input struct {
	// Markdown is the source of the message; it may be empty only when Sheet is given.
	Markdown string
	// Sheet is the JSON of the window as the agent will send it; nil when there is none.
	Sheet json.RawMessage
}

// Issue is one thing the agent has to correct, with its place (richtext.Issue; the place of the markdown of a window is In).
type Issue struct {
	// Code is the reason: a refusal of the chart check, or of the whole source.
	Code string `json:"code"`
	// Path is the JSON path inside the chart, such as "encoding.y.field"; empty for the whole chart or source.
	Path string `json:"path,omitempty"`
	// Line is the 1-based line of the source where the chart fence starts; 0 for the whole source.
	Line int `json:"line,omitempty"`
	// Chart is the 1-based number of the chart fence among the chart fences of the source; 0 for the whole source.
	Chart int `json:"chart,omitempty"`
	// In names the markdown of the window the issue is in ("intro", "blocks[2].text"); empty for the message.
	In string `json:"in,omitempty"`
}

// Counted is what a message spends of one of its bounds.
type Counted struct {
	// Used is what the source spends; Limit is the bound.
	Used  int `json:"used"`
	Limit int `json:"limit"`
}

// Usage is what the message spends of the bounds that every surface shares. The length of the text is a count only: the
// limit of it differs by surface and the product never reports it to the agent (D-169 item 4); a text too long for its surface
// is carried in a file by the product, never cut.
type Usage struct {
	// Characters is the length of the source in characters.
	Characters int `json:"characters"`
	// Nodes is the nodes of the parsed tree.
	Nodes Counted `json:"nodes"`
	// TableCells is the cells of all the tables.
	TableCells Counted `json:"tableCells"`
	// Charts is the chart blocks that are charts.
	Charts Counted `json:"charts"`
	// ChartPoints is the rows of data of the largest chart.
	ChartPoints Counted `json:"chartPoints"`
}

// SheetProblem is one refusal of the window with its place (agentsheet.Problem).
type SheetProblem struct {
	// Code is the reason.
	Code string `json:"code"`
	// Path is the JSON path of the place, such as "blocks[2].options[0].label"; empty for the whole window.
	Path string `json:"path,omitempty"`
	// Limit is the limit that was passed, when the code is about one.
	Limit int `json:"limit,omitempty"`
}

// SheetReport is the check of the window.
type SheetReport struct {
	// OK is true when the window passes.
	OK bool `json:"ok"`
	// Problems lists every refusal, so the agent corrects them all at once.
	Problems []SheetProblem `json:"problems"`
	// Bytes is the size of the window as it was sent; Blocks and Questions are what a window that passes holds.
	Bytes     Counted `json:"bytes"`
	Blocks    Counted `json:"blocks"`
	Questions Counted `json:"questions"`
}

// Output is the answer of the check: whether the message and the window pass, what is wrong and where, what they spend
// of the bounds, and how the places that show no markup will read the message.
type Output struct {
	// OK is true when there is nothing to correct in the message and in the window.
	OK bool `json:"ok"`
	// Issues lists every thing to correct in the message (and in the markdown of the window), in the order of the source.
	Issues []Issue `json:"issues"`
	// Usage is what the message spends of its bounds.
	Usage Usage `json:"usage"`
	// NotificationText is how a notification reads the message: the words of its preview (a table as «Таблица N×M»), every spoiler as six
	// braille dots, cut as a notification cuts it.
	NotificationText string `json:"notificationText"`
	// PreviewText is how a row of a list reads the message: the same projection cut to the length of a list row.
	PreviewText string `json:"previewText"`
	// Sheet is the check of the window; absent when none was sent.
	Sheet *SheetReport `json:"sheet,omitempty"`
}

// Check is the scenario of the rich_check tool: it parses a message as the product parses it, checks a window as the product
// checks it, and answers without storing or sending anything. The parser and the checks are those of the origin (richtext,
// agentsheet), so an agent that is told "no problems" is not refused at the reception for what the check looks at.
type Check struct {
	// AllowSheet says whether the surface takes a window; only Work does (D-183 item 4). A window sent where it is not taken is
	// refused as invalid, the way the schema of the tool of that surface has no such field.
	AllowSheet bool
}

// Execute checks the message and the window of in. It returns [tools.ErrInvalid] for an input that is not a check at all: no
// text and no window, text that is not UTF-8, or a window where the surface takes none.
func (u Check) Execute(in Input) (Output, error) {
	hasSheet := len(in.Sheet) > 0
	if !utf8.ValidString(in.Markdown) || (in.Markdown == "" && !hasSheet) || (hasSheet && !u.AllowSheet) {
		return Output{}, tools.ErrInvalid
	}
	out := Output{Issues: []Issue{}}
	if in.Markdown != "" {
		u.checkMessage(in.Markdown, &out)
	} else {
		out.Usage = emptyUsage()
	}
	if hasSheet {
		out.Sheet = checkSheet(in.Sheet, &out)
	}
	out.OK = len(out.Issues) == 0 && (out.Sheet == nil || out.Sheet.OK)
	return out, nil
}

func emptyUsage() Usage {
	return Usage{
		Nodes:       Counted{Limit: conversation.MaxContentNodes},
		TableCells:  Counted{Limit: conversation.MaxTableCells},
		Charts:      Counted{Limit: conversation.MaxChartsPerMessage},
		ChartPoints: Counted{Limit: conversation.MaxChartPoints},
	}
}

// checkMessage fills the issues, the usage and the two projections of out from the markdown of the message.
func (Check) checkMessage(source string, out *Output) {
	report := richtext.Check(source)
	out.Issues = append(out.Issues, richIssues(report.Issues, "")...)
	out.Usage = emptyUsage()
	out.Usage.Characters = utf8.RuneCountInString(source)
	if report.Rejection != "" {
		// A refused source has no tree and no projection of its own: a notice still must not show a spoiler as written.
		masked := richtext.NotificationText(source)
		out.NotificationText = notification.Body(masked)
		out.PreviewText, _ = conversation.CutRunes(masked, conversation.PreviewRunes)
		return
	}
	out.Usage.Nodes.Used = report.Usage.Nodes
	out.Usage.TableCells.Used = report.Usage.TableCells
	out.Usage.Charts.Used = report.Usage.Charts
	out.Usage.ChartPoints.Used = largestChart(source)
	// The two projections are those of the places that read the message (a notification, the row of a list), not the stored plain text.
	out.NotificationText = notification.Body(report.NotificationText)
	out.PreviewText = report.PreviewText
}

// richIssues maps the issues of the check of a source; in names the markdown of a window they are in.
func richIssues(list []richtext.Issue, in string) []Issue {
	out := make([]Issue, len(list))
	for i, issue := range list {
		out[i] = Issue{Code: issue.Code, Path: issue.Path, Line: issue.Line, Chart: issue.Chart, In: in}
	}
	return out
}

// largestChart is the rows of data of the biggest chart the source draws, 0 without one. The tree of a chart keeps the JSON that
// passed the check, so a chart that is in it has its rows.
func largestChart(source string) int {
	c, err := richtext.Parse(conversation.FormatMarkdown, source)
	if err != nil || c == nil {
		return 0
	}
	largest := 0
	var walk func(nodes []conversation.Node)
	walk = func(nodes []conversation.Node) {
		for _, n := range nodes {
			if n.Kind == conversation.NodeChart {
				var spec struct {
					Data struct {
						Values []json.RawMessage `json:"values"`
					} `json:"data"`
				}
				if json.Unmarshal([]byte(n.Text), &spec) == nil {
					largest = max(largest, len(spec.Data.Values))
				}
			}
			walk(n.Children)
		}
	}
	walk(c.Blocks)
	return largest
}

// checkSheet checks the window with the checks of the origin and, when it passes, the markdown in it as a message is checked; the
// issues of that markdown join the issues of out, each with the place it is in.
func checkSheet(raw json.RawMessage, out *Output) *SheetReport {
	report := &SheetReport{
		Problems: []SheetProblem{},
		Bytes:    Counted{Used: len(raw), Limit: agentsheet.MaxSpecBytes},
		Blocks:   Counted{Limit: agentsheet.MaxBlocks}, Questions: Counted{Limit: agentsheet.MaxQuestions},
	}
	sheet, problems := agentsheet.Read(raw)
	for _, p := range problems {
		report.Problems = append(report.Problems, SheetProblem{Code: string(p.Code), Path: p.Path, Limit: p.Limit})
	}
	report.OK = len(problems) == 0
	if !report.OK {
		return report
	}
	report.Blocks.Used = len(sheet.Blocks)
	if sheet.Intro != "" {
		out.Issues = append(out.Issues, richIssues(richtext.Check(sheet.Intro).Issues, "intro")...)
	}
	for i, block := range sheet.Blocks {
		if block.Kind == agentsheet.KindQuestion {
			report.Questions.Used++
			continue
		}
		out.Issues = append(out.Issues, richIssues(richtext.Check(block.Text).Issues, "blocks["+strconv.Itoa(i)+"].text")...)
	}
	return report
}
