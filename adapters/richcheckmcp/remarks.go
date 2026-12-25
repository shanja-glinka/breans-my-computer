package richcheckmcp

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/richcheck"
)

// Remarks is the check of a message an assistant is about to send (IMPL-083, D-189 item 4): the rich_check rules of the product,
// given as short remarks the agent can fix; nil when the message passes. The host runs it before a say leaves the computer.
func Remarks(markdown string) []string {
	out, err := richcheck.Check{}.Execute(richcheck.Input{Markdown: markdown})
	if err != nil {
		return []string{err.Error()}
	}
	if out.OK {
		return nil
	}
	remarks := make([]string, 0, len(out.Issues))
	for _, issue := range out.Issues {
		where := ""
		if issue.Line > 0 {
			where = fmt.Sprintf(" (line %d)", issue.Line)
		}
		remarks = append(remarks, issue.Code+where)
	}
	return remarks
}
