package workapi

// The size bound of one answer that carries a page. Every answer fits MaxResponseBytes (8 MiB), whatever the
// work holds, because the page is bounded and the texts are not in it.
//
// Escaping. writeReply encodes without HTML escaping, so only '"', '\', U+2028 and U+2029 are escaped, and
// the last two take 6 bytes for 3. Every id and reason that a request may carry is checked to be valid UTF-8
// without control characters (checkID, checkReason), so a checked text of n bytes encodes to at most 2n
// bytes, plus 2 quotes. The domain builds no other string that a page carries: the goal, the question and
// message texts, the results and the evidence are replaced by their lengths. The attempt and execution request
// ids that the schedule creates come from the id generator, which makes UUIDs of 36 bytes, so they are shorter than
// the checked ids.
//
// Fields. Let E = 2·128 + 2 + 24 = 282 bytes be the bound of one id field with its key, quotes and separator
// (the longest key is execution_request_id). Let R = 2·256 + 2 + 16 = 530 bytes be the bound of failure_reason.
// Let F = 600 bytes be the bound of the fixed part of one record: the enum words, the integers and the braces.
//
// Records. An item view holds 8 id fields (id, author_id, lead_id, assignee_id, addressed_to, parent_id,
// source_message_id, handover_to), at most MaxListedPerItem = 3 depends_on ids, one failure_reason and the
// fixed part: 8E + 3E + R + F = 4232 bytes. An attempt view holds 4 id fields and one submitted_by: 5E + F = 2010
// bytes. A question view holds 4 id fields: 4E + F = 1728 bytes. A page lists at most three attempts and three
// questions per item: 3·2010 + 3·1728 = 11214 bytes. One item of a page is at most 4232 + 11214 = 15446 bytes.
//
// Page. A state page holds at most MaxPageLimit = 500 items: 500 · 15446 = 7 723 000 bytes. Its header is the
// work configuration, which came from one register request of at most MaxRequestBytes (64 KiB). Its strings
// encode to at most twice their decoded length, so the header is at most 2·65 536 + 4 096 = 135 168 bytes. The
// projection is a state word, a sequence number and a hint of under 128 bytes, so it adds less than 256 bytes. The
// counts, the cursor and the envelope add less than 1 KiB. The total is at most 7 859 448 bytes, which is less
// than 8 388 608 = MaxResponseBytes.
//
// Other pages. A messages page holds at most 500 message views of 5E + F = 2010 bytes: 1 005 000 bytes. A
// command answer holds at most seven item views (see touchedItems) of 4232 bytes: 29 624 bytes. A single item,
// question or message answer holds one text, which the request bound limits to MaxRequestBytes.
//
// History. A history page holds at most 500 entries of one kind. An attempt view is 5E + F = 2010 bytes, so the
// largest page is 500 · 2010 = 1 005 000 bytes; a question view is 4E + F = 1728 bytes, and a dependency id is at most
// 2·128 + 2 + 1 = 259 bytes with its separator. The kind is one of three fixed words, and the item id and the cursor
// are checked ids of at most 258 bytes encoded, so the envelope adds less than 1 KiB. The page is at most 1 006 024
// bytes. Its entries carry ids, outcomes and byte counts, and no texts (view.go).
//
// TestStatePageWorstCaseFitsTheLimit builds a page of this size with the longest ids and reasons and checks it
// through the socket.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// pagePayload is the payload of the load and messages operations. After is the cursor, which names the last
// entry of the previous page; an empty After starts at the first entry. Limit is the number of entries; zero
// means workv1.DefaultPageLimit.
type pagePayload struct {
	After string `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// readPage decodes the page payload of req and returns its cursor and its limit. A cursor that is too long,
// a limit outside 1 to workv1.MaxPageLimit, and an undeclared field are errors that wrap errInvalidPayload.
func readPage(req workv1.Request) (after string, limit int, err error) {
	var p pagePayload
	if err := decodeStrict(req.Payload, &p); err != nil {
		return "", 0, err
	}
	if err := checkID(p.After); err != nil {
		return "", 0, err
	}
	limit, err = pageLimit(p.Limit)
	if err != nil {
		return "", 0, err
	}
	return p.After, limit, nil
}

// pageLimit returns the limit of a page request: workv1.DefaultPageLimit when the request names none, and the limit
// itself when it lies between 1 and workv1.MaxPageLimit. Any other limit is an error that wraps errInvalidPayload.
func pageLimit(limit int) (n int, err error) {
	switch {
	case limit == 0:
		return workv1.DefaultPageLimit, nil
	case limit < 0 || limit > workv1.MaxPageLimit:
		return 0, fmt.Errorf("%w: the limit is outside 1 to %d", errInvalidPayload, workv1.MaxPageLimit)
	}
	return limit, nil
}

// window returns the bounds of the page of at most limit entries that follows the cursor after. The entries
// are n in number and id names the entry at an index. An empty cursor starts at the first entry, and a cursor
// that names no entry is an error that wraps errInvalidPayload.
func window(n int, id func(int) string, after string, limit int) (start, end int, err error) {
	if after != "" {
		start = -1
		for i := range n {
			if id(i) == after {
				start = i + 1
				break
			}
		}
		if start < 0 {
			return 0, 0, fmt.Errorf("%w: the cursor names no entry of the work", errInvalidPayload)
		}
	}
	return start, min(start+limit, n), nil
}

// statePage returns the page of the state that follows the cursor after, of at most limit items. The items are
// in the order of their accepted seq and then of their id. The page lists the attempts and the questions of its
// items only, the newest MaxListedPerItem of each item, and its NextAfter names the last item when more remain.
func statePage(st work.State, after string, limit int) (workv1.State, error) {
	items := slices.Clone(st.Items)
	slices.SortFunc(items, func(a, b work.Item) int {
		if c := cmp.Compare(a.AcceptedSeq, b.AcceptedSeq); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	start, end, err := window(len(items), func(i int) string { return items[i].ID }, after, limit)
	if err != nil {
		return workv1.State{}, err
	}
	page := items[start:end]
	onPage := map[string]bool{}
	for _, it := range page {
		onPage[it.ID] = true
	}
	attemptsOf := map[string][]work.Attempt{}
	attemptCount := map[string]int{}
	for _, at := range st.Attempts {
		attemptCount[at.ItemID]++
		if onPage[at.ItemID] {
			attemptsOf[at.ItemID] = append(attemptsOf[at.ItemID], at)
		}
	}
	questionsOf := map[string][]work.Question{}
	questionCount := map[string]int{}
	for _, q := range st.Questions {
		questionCount[q.ItemID]++
		if onPage[q.ItemID] {
			questionsOf[q.ItemID] = append(questionsOf[q.ItemID], q)
		}
	}
	view := workv1.State{
		Work:      configOf(st.Work),
		Counts:    countsOf(st),
		Items:     make([]workv1.Item, 0, len(page)),
		Attempts:  []workv1.Attempt{},
		Questions: []workv1.Question{},
		NextSeq:   st.NextSeq,
	}
	for _, it := range page {
		view.Items = append(view.Items, itemView(it, attemptCount[it.ID], questionCount[it.ID]))
		for _, at := range lastN(attemptsOf[it.ID], workv1.MaxListedPerItem) {
			view.Attempts = append(view.Attempts, attemptView(st, at))
		}
		for _, q := range lastN(questionsOf[it.ID], workv1.MaxListedPerItem) {
			view.Questions = append(view.Questions, questionView(q))
		}
	}
	if end < len(items) {
		view.NextAfter = items[end-1].ID
	}
	return view, nil
}

// messagePage returns the page of the kept messages that follows the cursor after, of at most limit messages,
// in the order of their seq. Its NextAfter names the last message when more remain.
func messagePage(st work.State, after string, limit int) (workv1.MessagePage, error) {
	msgs := slices.Clone(st.Messages)
	slices.SortFunc(msgs, func(a, b work.Message) int {
		if c := cmp.Compare(a.Seq, b.Seq); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	start, end, err := window(len(msgs), func(i int) string { return msgs[i].ID }, after, limit)
	if err != nil {
		return workv1.MessagePage{}, err
	}
	page := workv1.MessagePage{Messages: make([]workv1.Message, 0, end-start)}
	for _, m := range msgs[start:end] {
		page.Messages = append(page.Messages, messageView(m))
	}
	if end < len(msgs) {
		page.NextAfter = msgs[end-1].ID
	}
	return page, nil
}

// load returns one page of the state of the work named by req.WorkID.
func (s *Server) load(ctx context.Context, req workv1.Request) workv1.Response {
	after, limit, err := readPage(req)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	st, err := s.deps.States.Load(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	page, err := statePage(st, after, limit)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	status, err := s.deps.States.Projection(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	page.Projection = projectionView(status)
	withExecutorNotes(page.Items, st, s.deps.Notes)
	return workv1.Response{V: workv1.Version, State: &page}
}

// messages returns one page of the kept messages of the work named by req.WorkID.
func (s *Server) messages(ctx context.Context, req workv1.Request) workv1.Response {
	after, limit, err := readPage(req)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	st, err := s.deps.States.Load(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	page, err := messagePage(st, after, limit)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	return workv1.Response{V: workv1.Version, Messages: &page}
}

// historyPayload is the payload of the history operation: the item whose history to read, the list of that item that
// the page holds, and the cursor and the limit, which read as they do in the other page operations.
type historyPayload struct {
	ItemID string `json:"item_id"`
	Kind   string `json:"kind"`
	After  string `json:"after,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// readHistory decodes the payload of a history request and returns it with its limit. An item id that is empty or
// does not fit checkID, a kind that is none of the three kinds, a cursor that does not fit checkID, a limit outside
// 1 to workv1.MaxPageLimit, and an undeclared field are errors that wrap errInvalidPayload.
func readHistory(req workv1.Request) (p historyPayload, limit int, err error) {
	err = decodeStrict(req.Payload, &p)
	if err != nil {
		return historyPayload{}, 0, err
	}
	if p.ItemID == "" {
		return historyPayload{}, 0, fmt.Errorf("%w: the history names no item", errInvalidPayload)
	}
	if idErr := checkID(p.ItemID); idErr != nil {
		return historyPayload{}, 0, idErr
	}
	switch p.Kind {
	case workv1.HistoryAttempts, workv1.HistoryQuestions, workv1.HistoryDependencies:
	default:
		return historyPayload{}, 0, fmt.Errorf("%w: the kind is not attempts, questions or dependencies", errInvalidPayload)
	}
	if idErr := checkID(p.After); idErr != nil {
		return historyPayload{}, 0, idErr
	}
	limit, err = pageLimit(p.Limit)
	if err != nil {
		return historyPayload{}, 0, err
	}
	return p, limit, nil
}

// slicePage returns the entries of list that the page of at most limit entries after the cursor after holds, and the
// cursor of the next page, which is the id of the last entry of the page when more entries remain. An empty cursor
// starts at the first entry, and a cursor that names no entry of list is an error that wraps errInvalidPayload.
func slicePage[T any](list []T, id func(T) string, after string, limit int) (part []T, next string, err error) {
	start, end, err := window(len(list), func(i int) string { return id(list[i]) }, after, limit)
	if err != nil {
		return nil, "", err
	}
	if end < len(list) {
		next = id(list[end-1])
	}
	return list[start:end], next, nil
}

// historyOf returns the page of the history of the item it that follows the cursor after, of at most limit entries of
// the list that kind names. The entries are in stored order: the attempts in generation order, because the schedule
// appends each attempt with the next generation of its item; the questions in the order they were asked; and the
// dependency ids in the order they were added. A cursor that names no entry of that list is an error that wraps
// errInvalidPayload.
func historyOf(st work.State, it work.Item, kind, after string, limit int) (workv1.HistoryPage, error) {
	page := workv1.HistoryPage{Kind: kind, ItemID: it.ID}
	switch kind {
	case workv1.HistoryAttempts:
		var list []work.Attempt
		for _, at := range st.Attempts {
			if at.ItemID == it.ID {
				list = append(list, at)
			}
		}
		part, next, err := slicePage(list, func(at work.Attempt) string { return at.ExecutionRequestID }, after, limit)
		if err != nil {
			return workv1.HistoryPage{}, err
		}
		for _, at := range part {
			page.Attempts = append(page.Attempts, attemptView(st, at))
		}
		page.NextAfter = next
	case workv1.HistoryQuestions:
		var list []work.Question
		for _, q := range st.Questions {
			if q.ItemID == it.ID {
				list = append(list, q)
			}
		}
		part, next, err := slicePage(list, func(q work.Question) string { return q.ID }, after, limit)
		if err != nil {
			return workv1.HistoryPage{}, err
		}
		for _, q := range part {
			page.Questions = append(page.Questions, questionView(q))
		}
		page.NextAfter = next
	case workv1.HistoryDependencies:
		part, next, err := slicePage(it.DependsOn, func(id string) string { return id }, after, limit)
		if err != nil {
			return workv1.HistoryPage{}, err
		}
		page.Dependencies = part
		page.NextAfter = next
	default:
		return workv1.HistoryPage{}, fmt.Errorf("%w: the kind is not attempts, questions or dependencies", errInvalidPayload)
	}
	return page, nil
}

// history returns one page of the full history of the item that the payload names: its attempts, its questions or
// its dependency ids, in stored order. Like load, the page carries no texts; each text is read by its own operation.
func (s *Server) history(ctx context.Context, req workv1.Request) workv1.Response {
	p, limit, err := readHistory(req)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	st, err := s.deps.States.Load(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	i := slices.IndexFunc(st.Items, func(it work.Item) bool { return it.ID == p.ItemID })
	if i < 0 {
		return failed(workv1.CodeNotFound, "the work holds no item with this id")
	}
	page, err := historyOf(st, st.Items[i], p.Kind, p.After, limit)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	return workv1.Response{V: workv1.Version, History: &page}
}
