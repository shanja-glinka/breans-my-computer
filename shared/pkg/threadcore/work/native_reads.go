package work

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

const (
	// NativeReadDefaultBytes is the default source-page content allowance.
	NativeReadDefaultBytes = 8 << 10
	// NativeReadMaxBytes is the largest source-page content allowance.
	NativeReadMaxBytes = 128 << 10
	// NativeReadStaleCode identifies a source version that changed during pagination.
	NativeReadStaleCode = "native_read_stale"
	nativeReadMaxBlocks = 32
)

// ReadNative returns one versioned page from the current attempt's native work data. It is pure: it does not mutate state,
// move a cursor, or write a receipt. The host records AcceptancePages with the exact participant and attempt only after it
// returns this page to that participant. The host filters prior coverage to successful completed attempts of this same
// participant before passing it to acceptance or Settle.
func (s State) ReadNative(in ReadNativeInput) (NativeReadPage, error) {
	ai, actor, itemIndex, err := s.nativeReadAttempt(in.ExecutionRequestID)
	if err != nil {
		return NativeReadPage{}, err
	}
	budget, err := nativeReadBudget(in.Operation, in.MaxBytes)
	if err != nil {
		return NativeReadPage{}, err
	}
	if err := nativeReadSelectors(in); err != nil {
		return NativeReadPage{}, err
	}
	base := NativeReadPage{
		WorkID:             s.Work.ID,
		ExecutionRequestID: in.ExecutionRequestID,
		ParticipantID:      actor,
		ItemID:             s.Items[itemIndex].ID,
		Role:               s.Attempts[ai].Snapshot.Role,
		Operation:          in.Operation,
	}
	query := s.nativeReadQuery(in, actor)

	switch in.Operation {
	case NativeListParticipants:
		records := s.nativeParticipants(actor)
		version := nativeReadVersion(records)
		offset, _, err := nativeReadPosition(in, query, version, len(records))
		if err != nil {
			return NativeReadPage{}, err
		}
		page, next, err := nativeRecordPage(records, offset, budget, nativeParticipantBytes)
		if err != nil {
			return NativeReadPage{}, err
		}
		base.Version = version
		base.Participants = page
		base.NextCursor = nativeNextCursor(query, version, next, 0, len(records))
		return base, nil

	case NativeListTasks:
		records := s.nativeTasks(ai, actor)
		version := nativeReadVersion(records)
		offset, _, err := nativeReadPosition(in, query, version, len(records))
		if err != nil {
			return NativeReadPage{}, err
		}
		page, next, err := nativeRecordPage(records, offset, budget, nativeTaskBytes)
		if err != nil {
			return NativeReadPage{}, err
		}
		base.Version = version
		base.Tasks = page
		base.NextCursor = nativeNextCursor(query, version, next, 0, len(records))
		return base, nil

	case NativeListSources:
		records := s.nativeSources(ai, actor)
		version := nativeReadVersion(records)
		offset, _, err := nativeReadPosition(in, query, version, len(records))
		if err != nil {
			return NativeReadPage{}, err
		}
		page, next, err := nativeRecordPage(records, offset, budget, func(ref NativeSourceRef) int { return len(ref.Kind) + len(ref.ID) + len(ref.ItemID) })
		if err != nil {
			return NativeReadPage{}, err
		}
		base.Version, base.Sources = version, page
		base.NextCursor = nativeNextCursor(query, version, next, 0, len(records))
		return base, nil

	case NativeReadSource:
		source, err := s.nativeSource(ai, actor, in.SourceKind, in.SourceID)
		if err != nil {
			return NativeReadPage{}, err
		}
		version := source.Version
		offset, subOffset, err := nativeReadPosition(in, query, version, len(source.Blocks))
		if err != nil {
			return NativeReadPage{}, err
		}
		fullBlocks := source.Blocks
		page, nextBlock, nextOffset, err := nativeSourceBlocksPage(fullBlocks, offset, subOffset, budget)
		if err != nil {
			return NativeReadPage{}, err
		}
		source.Blocks = page
		base.Version = version
		base.Source = &source
		base.NextCursor = nativeNextCursor(query, version, nextBlock, nextOffset, len(fullBlocks))
		return base, nil

	case NativeListAttachments:
		records := s.nativeAttachments(itemIndex)
		version := nativeReadVersion(records)
		offset, _, err := nativeReadPosition(in, query, version, len(records))
		if err != nil {
			return NativeReadPage{}, err
		}
		page, next, err := nativeRecordPage(records, offset, budget, func(r NativeAttachmentRecord) int { return len(r.ID) + len(r.Name) + len(r.Path) + 96 })
		if err != nil {
			return NativeReadPage{}, err
		}
		base.Version, base.Attachments = version, page
		base.NextCursor = nativeNextCursor(query, version, next, 0, len(records))
		return base, nil

	case NativeReadAttachment:
		for _, r := range s.nativeAttachments(itemIndex) {
			if r.ID == in.SourceID {
				base.Version = nativeReadVersion(r)
				base.Attachments = []NativeAttachmentRecord{r}
				return base, nil
			}
		}
		return NativeReadPage{}, fmt.Errorf("%w: file %q is not attached to a message you are shown; list the files with list_attachments", ErrNotFound, in.SourceID)

	case NativeReadContinuation:
		pages, err := s.nativeContinuation(actor)
		if err != nil {
			return NativeReadPage{}, err
		}
		version := s.Continuation.NoteDigest
		offset, _, err := nativeReadPosition(in, query, version, len(pages))
		if err != nil {
			return NativeReadPage{}, err
		}
		page := pages[offset]
		base.Version, base.Continuation = version, &page
		base.NextCursor = nativeNextCursor(query, version, offset+1, 0, len(pages))
		return base, nil

	case NativeReadResultPacket:
		packet, pages, err := s.nativeResultPacket(actor, in.ItemID)
		if err != nil {
			return NativeReadPage{}, err
		}
		version := packet.PacketVersion
		offset, _, err := nativeReadPosition(in, query, version, len(pages))
		if err != nil {
			return NativeReadPage{}, err
		}
		page := packet
		page.PageNumber = offset + 1
		page.PageCount = len(pages)
		page.Text = pages[offset]
		if len(page.Text) > budget {
			return NativeReadPage{}, fmt.Errorf("%w: canonical packet page %d is %d bytes; retry with max_bytes at least %d", ErrInvalid, page.PageNumber, len(page.Text), len(page.Text))
		}
		base.Version = version
		base.ResultPacket = &page
		base.AcceptancePages = []AcceptancePageRef{{ItemID: page.ItemID, PacketVersion: version, PageNumber: page.PageNumber}}
		base.NextCursor = nativeNextCursor(query, version, offset+1, 0, len(pages))
		return base, nil

	default:
		return NativeReadPage{}, fmt.Errorf("%w: unknown native read operation %q", ErrInvalid, in.Operation)
	}
}

// nativeAttachments lists the files of the messages the data layer of the item at position ii shows: the same predicate as the layer,
// so a participant reads a file exactly when it is told of it.
func (s State) nativeAttachments(ii int) []NativeAttachmentRecord {
	var out []NativeAttachmentRecord
	incoming := s.incomingMessage(ii)
	for _, f := range s.ShownFiles(ii) {
		r := NativeAttachmentRecord{VoiceDurationMs: f.VoiceDurationMs, VoiceOwn: f.VoiceOwn, ID: f.ID, MessageID: f.MessageID, Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256, State: f.State, Reason: f.Reason, Incoming: f.MessageID == incoming}
		if mi := s.messageIndex(f.MessageID); mi >= 0 {
			r.MessageSeq = s.Messages[mi].Seq
		}
		if f.State == FileDelivered {
			r.Path = AttachmentPath(f.ID, f.Name)
		}
		out = append(out, r)
	}
	return append(out, s.nativeOutAttachments(ii)...)
}

func nativeReadSelectors(in ReadNativeInput) error {
	for _, selector := range []struct{ field, value string }{
		{"item_id", in.ItemID}, {"source_kind", string(in.SourceKind)}, {"source_id", in.SourceID},
	} {
		allowed := in.Operation == NativeReadSource && selector.field != "item_id" || in.Operation == NativeReadResultPacket && selector.field == "item_id" ||
			in.Operation == NativeReadAttachment && selector.field == "source_id"
		if !allowed && selector.value != "" {
			return NativeReadInputError{Operation: in.Operation, Field: selector.field, TargetID: selector.value, Problem: "is not accepted by this operation; omit it"}
		}
		if allowed && selector.value == "" {
			return NativeReadInputError{Operation: in.Operation, Field: selector.field, Problem: "is required; copy its exact value from the appropriate source or task record"}
		}
	}
	return nil
}

func (s State) nativeReadAttempt(requestID string) (attemptIndex int, participantID string, itemIndex int, failure error) {
	if !s.registered() {
		return -1, "", -1, fmt.Errorf("%w: work is not registered", ErrNotFound)
	}
	if requestID == "" {
		return -1, "", -1, fmt.Errorf("%w: a native read needs the current execution request id", ErrInvalid)
	}
	ai := s.attemptIndex(requestID)
	if ai < 0 {
		return -1, "", -1, fmt.Errorf("%w: attempt %q", ErrNotFound, requestID)
	}
	a := s.Attempts[ai]
	if a.Outcome != OutcomeOpen || s.disposition(ai) != threadcore.DispositionJudge {
		return -1, "", -1, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, requestID)
	}
	_, ok := s.participant(a.ParticipantID)
	if !ok {
		return -1, "", -1, fmt.Errorf("%w: participant %q", ErrNotFound, a.ParticipantID)
	}
	ii := s.itemIndex(a.ItemID)
	if ii < 0 {
		return -1, "", -1, fmt.Errorf("%w: item %q", ErrNotFound, a.ItemID)
	}
	return ai, a.ParticipantID, ii, nil
}

func nativeReadBudget(operation NativeReadOperation, requested int) (int, error) {
	if requested == 0 {
		if operation == NativeReadResultPacket {
			return contextAcceptResultCap, nil
		}
		return NativeReadDefaultBytes, nil
	}
	if requested < 1 || requested > NativeReadMaxBytes {
		return 0, fmt.Errorf("%w: max_bytes must be from 1 through %d", ErrInvalid, NativeReadMaxBytes)
	}
	return requested, nil
}

type nativeReadCursor struct {
	Query     string
	Version   string
	Offset    int
	SubOffset int
}

func (s State) nativeReadQuery(in ReadNativeInput, actor string) string {
	payload, _ := json.Marshal(struct {
		WorkID             string
		ExecutionRequestID string
		ParticipantID      string
		Operation          NativeReadOperation
		ItemID             string
		SourceKind         NativeSourceKind
		SourceID           string
	}{s.Work.ID, in.ExecutionRequestID, actor, in.Operation, in.ItemID, in.SourceKind, in.SourceID})
	return nativeReadVersion(string(payload))
}

func nativeReadPosition(in ReadNativeInput, query, version string, length int) (offset, subOffset int, failure error) {
	if in.Version != "" && in.Version != version {
		return 0, 0, coded(ErrConflict, NativeReadStaleCode,
			"requested version %q does not match this read's version %q; restart without version or cursor", in.Version, version)
	}
	if in.Cursor == "" {
		return 0, 0, nil
	}
	if in.Version == "" {
		return 0, 0, NativeReadInputError{Operation: in.Operation, Field: "version", Problem: "a continuation cursor needs the version returned by that same read"}
	}
	raw, err := base64.RawURLEncoding.DecodeString(in.Cursor)
	if err != nil {
		return 0, 0, NativeReadInputError{Operation: in.Operation, Field: "cursor", Problem: "is malformed; restart without version or cursor"}
	}
	var cursor nativeReadCursor
	if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Offset < 0 || cursor.SubOffset < 0 {
		return 0, 0, NativeReadInputError{Operation: in.Operation, Field: "cursor", Problem: "is malformed; restart without version or cursor"}
	}
	if cursor.Version != version {
		return 0, 0, coded(ErrConflict, NativeReadStaleCode,
			"the source changed from cursor version %q to %q; restart the read with the current version", cursor.Version, version)
	}
	if cursor.Query != query || cursor.Version != in.Version {
		return 0, 0, NativeReadInputError{Operation: in.Operation, Field: "cursor", Problem: "belongs to another read; restart without version or cursor"}
	}
	if cursor.Offset >= length && (length != 0 || cursor.Offset != 0) {
		return 0, 0, NativeReadInputError{Operation: in.Operation, Field: "cursor", Problem: "is past the last page; restart without version or cursor"}
	}
	return cursor.Offset, cursor.SubOffset, nil
}

func nativeNextCursor(query, version string, offset, subOffset, length int) string {
	if offset >= length {
		return ""
	}
	raw, _ := json.Marshal(nativeReadCursor{Query: query, Version: version, Offset: offset, SubOffset: subOffset})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func nativeReadVersion(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func nativeRecordPage[T any](records []T, offset, budget int, size func(T) int) (selected []T, nextOffset int, failure error) {
	if offset < 0 || offset > len(records) {
		return nil, offset, fmt.Errorf("%w: native read cursor is past the last record", ErrInvalid)
	}
	page := make([]T, 0)
	used := 0
	for i := offset; i < len(records); i++ {
		bytes := size(records[i])
		if bytes > budget && len(page) == 0 {
			return nil, offset, fmt.Errorf("%w: one record needs %d bytes; retry with max_bytes at least %d", ErrInvalid, bytes, bytes)
		}
		if used+bytes > budget {
			return page, i, nil
		}
		page = append(page, records[i])
		used += bytes
	}
	return page, len(records), nil
}

func nativeParticipantBytes(p NativeParticipantRecord) int {
	n := len(p.ID) + len(p.Kind) + len(p.DefaultRole)
	for _, role := range p.Roles {
		n += len(role)
	}
	for _, grant := range p.RoleGrants {
		n += len(grant.Key) + len(grant.Workspace) + nativeStringBytes(grant.Capabilities)
	}
	return n
}

func nativeTaskBytes(t NativeTaskRecord) int {
	return len(t.ID) + len(t.Version) + len(t.ParentID) + len(t.RootItemID) + len(t.SourceMessageID) + len(t.AuthorID) +
		len(t.RootAuthorID) + len(t.LeadID) + len(t.AssigneeID) + len(t.Role) + len(t.State) + len(t.Kind) + len(t.Goal) +
		len(t.ResultAttemptID) + len(t.ResultAuthorID) + len(t.ResultVersion) + nativeStringBytes(t.ConditionIDs) + nativeStringBytes(t.QuestionIDs) + nativeStringBytes(t.PeerMessageIDs) + nativeStringBytes(t.ResultAttemptIDs) + nativeStringBytes(t.DependsOn) + len(t.ReviewOf) + len(t.FixOf)
}

func nativeStringBytes(values []string) int {
	n := 0
	for _, value := range values {
		n += len(value)
	}
	return n
}

func (s State) nativeParticipants(actor string) []NativeParticipantRecord {
	participants := make([]NativeParticipantRecord, 0, len(s.Work.Participants))
	self, _ := s.participant(actor)
	for _, p := range s.Work.Participants {
		if self.kind() == ParticipantAmbient && p.ID != actor {
			continue
		}
		grants := cloneRoleGrants(p.RoleGrants)
		for i := range grants {
			if grants[i].Capabilities == nil {
				grants[i].Capabilities = []string{}
			}
		}
		participants = append(participants, NativeParticipantRecord{
			ID: p.ID, Kind: p.kind(), Roles: slices.Clone(p.Roles), DefaultRole: p.DefaultRole,
			RoleGrants: grants,
			Self:       p.ID == actor, Representative: p.ID == s.Work.RepresentativeID,
		})
	}
	return participants
}

func (s State) nativeTasks(ai int, actor string) []NativeTaskRecord {
	visible := s.nativeVisibleItems(ai, actor)
	var tasks []NativeTaskRecord
	for ii, it := range s.Items {
		if !visible[ii] {
			continue
		}
		root := s.Items[s.assignmentRoot(ii)]
		record := NativeTaskRecord{
			ID: it.ID, Revision: it.Revision, ParentID: it.ParentID, RootItemID: root.ID,
			SourceMessageID: root.SourceMessageID, AuthorID: it.AuthorID, RootAuthorID: root.AuthorID,
			LeadID: it.LeadID, AssigneeID: it.AssigneeID, Role: it.Role, State: it.State, Kind: it.kind(),
			Goal: it.Goal, GoalBytes: len(it.Goal), GoalComplete: true, GoalSourceID: it.ID, DependsOn: slices.Clone(it.DependsOn), ReviewOf: it.ReviewOf, FixOf: it.FixOf,
		}
		if r := s.standingResult(ii); r != nil {
			record.ResultAttemptID, record.ResultAuthorID = r.AttemptID, r.SubmittedBy
			record.ResultVersion = nativeReadVersion(struct {
				AttemptID, SubmittedBy, Text string
				Evidence                     []string
			}{r.AttemptID, r.SubmittedBy, r.Text, r.Evidence})
		}
		for _, c := range s.Conditions {
			if c.RootItemID == root.ID {
				record.ConditionIDs = append(record.ConditionIDs, c.ID)
			}
		}
		if len(record.Goal) > 1024 {
			record.Goal = ""
			record.GoalComplete = false
		}
		record.Version = nativeReadVersion(struct {
			Task            NativeTaskRecord
			FullGoalVersion string
		}{record, nativeReadVersion(it.Goal)})
		tasks = append(tasks, record)
	}
	return tasks
}

func (s State) nativeSources(ai int, actor string) []NativeSourceRef {
	visible := s.nativeVisibleItems(ai, actor)
	current := s.itemIndex(s.Attempts[ai].ItemID)
	limit := s.nativeInboxLimit(current, actor)
	var refs []NativeSourceRef
	add := func(kind NativeSourceKind, id, item string) {
		refs = append(refs, NativeSourceRef{Kind: kind, ID: id, ItemID: item})
	}
	for ii, it := range s.Items {
		if visible[ii] {
			add(NativeSourceItemGoal, it.ID, it.ID)
		}
	}
	for _, m := range s.Messages {
		if s.nativeHumanMessageVisible(m, current, visible, actor) {
			add(NativeSourceHumanMessage, m.ID, m.ItemID)
		}
	}
	for _, c := range s.Conditions {
		ii := s.itemIndex(c.RootItemID)
		if ii >= 0 && visible[ii] {
			add(NativeSourceCondition, c.ID, c.RootItemID)
		}
	}
	for _, q := range s.Questions {
		if s.nativeQuestionVisible(q, current, visible, actor) {
			add(NativeSourceQuestion, q.ID, q.ItemID)
		}
	}
	for _, m := range s.PeerMessages {
		if s.nativePeerMessageVisible(m, visible, actor, limit) {
			add(NativeSourcePeerMessage, m.ID, m.ItemID)
		}
	}
	for resultAI, a := range s.Attempts {
		if a.Result == nil {
			continue
		}
		ii := s.itemIndex(a.ItemID)
		if a.ParticipantID == actor && a.Result.SubmittedBy == actor || ii >= 0 && s.nativeResultReadable(ai, resultAI, visible) {
			add(NativeSourceResult, a.ID, a.ItemID)
		}
	}
	return refs
}

func (s State) nativeVisibleItems(ai int, actor string) []bool {
	visible := make([]bool, len(s.Items))
	add := func(ii int) {
		if ii >= 0 && ii < len(visible) {
			visible[ii] = true
		}
	}
	current := s.itemIndex(s.Attempts[ai].ItemID)
	if current < 0 {
		return visible
	}
	add(current)
	if p, ok := s.participant(actor); ok && p.kind() == ParticipantAmbient {
		return visible
	}
	// A strategic turn needs the results of direct-to-cooperator work too.
	// Scope this to the authenticated coordinator's own review of this
	// project's intake and delivery trees. Private unrelated tasks are absent.
	if s.Project != nil && (actor == s.Work.RepresentativeID && s.Project.review(s.Items[current].ID) >= 0 || actor == CooperatorID) {
		previous := make(map[string]bool)
		for _, g := range s.Project.Groups {
			for _, id := range g.Previous {
				previous[id] = true
			}
		}
		for _, p := range s.Project.Pages {
			for _, id := range p.Previous {
				previous[id] = true
			}
		}
		for i := range s.Items {
			root := s.Items[s.assignmentRoot(i)].ID
			if s.Project.group(root) >= 0 || s.Project.page(root) >= 0 || previous[root] {
				add(i)
			}
		}
	}
	for cur := current; cur >= 0; {
		parent := s.Items[cur].ParentID
		if parent == "" {
			parent = s.Items[cur].ReviewOf
		}
		if parent == "" {
			break
		}
		pi := s.itemIndex(parent)
		if pi < 0 || visible[pi] {
			break
		}
		add(pi)
		cur = pi
	}
	for _, dep := range s.Items[current].DependsOn {
		add(s.itemIndex(dep))
	}
	// The tasks the stage of the item follows are shown in its data layer whole or in parts (dependencyResults): the plan a
	// stage builds on, also for the review of that stage and for a fix after it. A dependency that was released is no longer
	// in DependsOn, so without this the participant saw the first part of the plan in its layer and could not read the rest
	// by its sources (IMPL-071, finding N22: the reviewer and the one who accepts never had the plan).
	for _, id := range s.stageAfter(s.Items[current]) {
		add(s.itemIndex(id))
	}
	if target := s.Items[current].FixOf; target != "" {
		add(s.itemIndex(target))
	}
	if target := s.Items[current].ReviewOf; target != "" {
		add(s.itemIndex(target))
	}
	if s.Work.Coop && s.Items[current].AssigneeID == s.cooperator() {
		for _, ii := range s.pictureItems() {
			add(ii)
		}
	}
	if s.coopLayer() {
		for ii, it := range s.Items {
			if it.AssigneeID == actor && openItem(it) {
				add(ii)
			}
		}
	}
	for _, m := range s.PeerMessages {
		if m.From == actor {
			add(s.itemIndex(m.ItemID))
		}
	}
	for _, q := range s.Questions {
		if q.AskedBy == actor {
			add(s.itemIndex(q.ItemID))
		}
	}
	// Earlier results authored by this same participant stay reachable by their exact attempt id. This permits reading one's
	// own previous work without opening another participant's unrelated assignment.
	for _, a := range s.Attempts {
		if a.ParticipantID == actor && a.Result != nil {
			add(s.itemIndex(a.ItemID))
		}
	}
	return visible
}

func (s State) nativeSource(ai int, actor string, kind NativeSourceKind, id string) (NativeSourceRecord, error) {
	visible := s.nativeVisibleItems(ai, actor)
	currentItemIndex := s.itemIndex(s.Attempts[ai].ItemID)
	currentRoot := s.Items[s.assignmentRoot(currentItemIndex)].ID
	base := NativeSourceRecord{WorkID: s.Work.ID, ID: id, Kind: kind}
	block := func(field, sourceID, author, text string, index int) NativeTextBlock {
		return NativeTextBlock{Field: field, SourceID: sourceID, AuthorID: author, Index: index, Text: text, TotalBytes: len(text), Complete: true}
	}
	switch kind {
	case NativeSourceItemGoal:
		ii := s.itemIndex(id)
		if ii < 0 {
			return NativeSourceRecord{}, fmt.Errorf("%w: item %q", ErrNotFound, id)
		}
		if !visible[ii] {
			return NativeSourceRecord{}, fmt.Errorf("%w: item goal %q is outside the current attempt's context", ErrForbidden, id)
		}
		it := s.Items[ii]
		root := s.Items[s.assignmentRoot(ii)]
		base.ItemID, base.RootItemID, base.ParentID = it.ID, root.ID, it.ParentID
		base.SourceMessageID, base.AuthorID, base.Role, base.State = root.SourceMessageID, it.AuthorID, it.Role, it.State
		base.Blocks = []NativeTextBlock{block("goal", it.ID, it.AuthorID, it.Goal, 0)}

	case NativeSourceHumanMessage:
		mi := s.messageIndex(id)
		if mi < 0 {
			return NativeSourceRecord{}, fmt.Errorf("%w: human message %q", ErrNotFound, id)
		}
		m := s.Messages[mi]
		if !s.nativeHumanMessageVisible(m, currentItemIndex, visible, actor) {
			return NativeSourceRecord{}, fmt.Errorf("%w: human message %q is outside the current attempt's context", ErrForbidden, id)
		}
		base.AuthorID, base.ItemID, base.SourceMessageID = m.AuthorID, m.ItemID, m.ID
		if m.ItemID != "" {
			base.RootItemID = s.Items[s.assignmentRoot(s.itemIndex(m.ItemID))].ID
		}
		base.Blocks = []NativeTextBlock{block("message", m.ID, m.AuthorID, m.Text, 0)}

	case NativeSourceCondition:
		ci := s.conditionIndex(id)
		if ci < 0 {
			return NativeSourceRecord{}, fmt.Errorf("%w: condition %q", ErrNotFound, id)
		}
		condition := s.Conditions[ci]
		rootIndex := s.itemIndex(condition.RootItemID)
		if rootIndex < 0 || !visible[rootIndex] && condition.RootItemID != currentRoot {
			return NativeSourceRecord{}, fmt.Errorf("%w: condition %q is outside the current assignment root", ErrForbidden, id)
		}
		mi := s.messageIndex(condition.MessageID)
		if mi < 0 || s.Messages[mi].ItemID != condition.RootItemID || s.Messages[mi].NeedsClarification {
			return NativeSourceRecord{}, fmt.Errorf("%w: the original message %q of condition %q is unavailable", ErrNotFound, condition.MessageID, id)
		}
		msg := s.Messages[mi]
		base.ItemID, base.RootItemID, base.SourceMessageID = condition.RootItemID, condition.RootItemID, condition.MessageID
		base.AuthorID, base.RecordedBy = msg.AuthorID, condition.AuthorID
		base.Blocks = []NativeTextBlock{
			block("original_message", msg.ID, msg.AuthorID, msg.Text, 0),
			block("interpretation", condition.ID, condition.AuthorID, condition.Interpretation, 0),
		}

	case NativeSourceQuestion:
		qi := s.questionIndex(id)
		if qi < 0 {
			return NativeSourceRecord{}, fmt.Errorf("%w: question %q", ErrNotFound, id)
		}
		q := s.Questions[qi]
		if !s.nativeQuestionVisible(q, currentItemIndex, visible, actor) {
			return NativeSourceRecord{}, fmt.Errorf("%w: question %q is outside the current attempt's context", ErrForbidden, id)
		}
		qiItem := s.itemIndex(q.ItemID)
		root := s.Items[s.assignmentRoot(qiItem)]
		base.ItemID, base.QuestionID, base.AuthorID = q.ItemID, q.ID, q.AskedBy
		base.RootItemID, base.SourceMessageID, base.AnswerMessageID = root.ID, root.SourceMessageID, q.AnswerMessageID
		base.Answered = q.AnswerMessageID != ""
		base.Blocks = []NativeTextBlock{block("question", q.ID, q.AskedBy, questionAsked(q), 0)}
		if q.AnswerMessageID != "" {
			if mi := s.messageIndex(q.AnswerMessageID); mi >= 0 {
				msg := s.Messages[mi]
				base.Blocks = append(base.Blocks, block("answer", msg.ID, msg.AuthorID, msg.Text, 0))
			} else if pi := s.peerIndex(q.AnswerMessageID); pi >= 0 {
				msg := s.PeerMessages[pi]
				base.Blocks = append(base.Blocks, block("answer", msg.ID, msg.From, msg.Text, 0))
			} else {
				return NativeSourceRecord{}, fmt.Errorf("%w: answer message %q of question %q is unavailable", ErrNotFound, q.AnswerMessageID, id)
			}
		}

	case NativeSourcePeerMessage:
		pi := s.peerIndex(id)
		if pi < 0 {
			return NativeSourceRecord{}, fmt.Errorf("%w: peer message %q", ErrNotFound, id)
		}
		m := s.PeerMessages[pi]
		participantIndex := s.participantIndex(actor)
		if participantIndex < 0 || !s.nativePeerMessageVisible(m, visible, actor, s.nativeInboxLimit(currentItemIndex, actor)) {
			return NativeSourceRecord{}, fmt.Errorf("%w: peer message %q is outside the current attempt's context", ErrForbidden, id)
		}
		itemIndex := s.itemIndex(m.ItemID)
		root := s.Items[s.assignmentRoot(itemIndex)]
		base.ItemID, base.RootItemID, base.SourceMessageID = m.ItemID, root.ID, root.SourceMessageID
		base.AuthorID = m.From
		if m.Kind == PeerAnswer {
			base.AnswerMessageID, base.Answered = m.ID, true
		}
		base.Blocks = []NativeTextBlock{block("message", m.ID, m.From, m.Text, 0)}

	case NativeSourceResult:
		resultAI := s.attemptIndexByID(id)
		if resultAI < 0 {
			return NativeSourceRecord{}, fmt.Errorf("%w: result attempt %q", ErrNotFound, id)
		}
		a := s.Attempts[resultAI]
		if a.Result == nil {
			return NativeSourceRecord{}, fmt.Errorf("%w: attempt %q has no result", ErrInvalidTransition, id)
		}
		resultItem := s.itemIndex(a.ItemID)
		own := a.ParticipantID == actor && a.Result.SubmittedBy == actor
		visibleResult := resultItem >= 0 && s.nativeResultReadable(ai, resultAI, visible)
		if !own && !visibleResult {
			return NativeSourceRecord{}, fmt.Errorf("%w: result attempt %q is outside the current attempt's context", ErrForbidden, id)
		}
		it := s.Items[resultItem]
		root := s.Items[s.assignmentRoot(resultItem)]
		base.ItemID, base.RootItemID, base.ParentID, base.SourceMessageID = it.ID, root.ID, it.ParentID, root.SourceMessageID
		base.AuthorID, base.Role, base.State = a.Result.SubmittedBy, it.Role, it.State
		base.AttemptID, base.ParticipantID = a.ID, a.ParticipantID
		base.Blocks = append(base.Blocks, block("result", a.ID, a.Result.SubmittedBy, a.Result.Text, 0))
		for i, evidence := range a.Result.Evidence {
			base.Blocks = append(base.Blocks, block("evidence", a.ID, a.Result.SubmittedBy, evidence, i+1))
		}

	default:
		return NativeSourceRecord{}, fmt.Errorf("%w: unknown native source kind %q", ErrInvalid, kind)
	}
	base.Version = nativeSourceVersion(base)
	return base, nil
}

func (s State) nativeHumanMessageVisible(m Message, currentItem int, visible []bool, actor string) bool {
	if m.NeedsClarification || m.ItemID == "" {
		return false
	}
	ii := s.itemIndex(m.ItemID)
	if ii < 0 {
		return false
	}
	root := s.Items[s.assignmentRoot(ii)]
	if visible[ii] && root.SourceMessageID == m.ID && m.ItemID == root.ID {
		return true
	}
	// A later review may be a separate root from the owner's original
	// direction. Expose that source, never unrelated controls or discussions.
	if s.Project != nil && m.AuthorID == s.Work.OwnerID && currentItem >= 0 &&
		(actor == CooperatorID && s.projectPhase(currentItem) != "" ||
			actor == s.Work.RepresentativeID && s.Project.review(s.Items[currentItem].ID) >= 0) {
		for _, d := range s.Project.Directions {
			if d.OwnerMessageID == m.ID && d.Author == m.AuthorID {
				return true
			}
		}
	}
	for _, q := range s.Questions {
		if q.AnswerMessageID == m.ID && s.nativeQuestionVisible(q, currentItem, visible, actor) {
			return true
		}
	}
	return false
}

func (s State) nativeQuestionVisible(q Question, currentItem int, visible []bool, actor string) bool {
	if q.internal() && q.AddressedTo == actor && q.Seq <= s.nativeInboxLimit(currentItem, actor) {
		return true
	}
	qi := s.itemIndex(q.ItemID)
	if qi >= 0 && visible[qi] && (qi == currentItem || q.AskedBy == actor) {
		return true
	}
	// The answer of a person the data layer of the current item lists in titlePersonAnswers is read under the same rule (IMPL-072 A5 step 1).
	if q.internal() || q.AnswerMessageID == "" || currentItem < 0 || currentItem >= len(s.Items) || s.Items[currentItem].AssigneeID != actor {
		return false
	}
	return slices.ContainsFunc(s.shownPersonAnswers(s.Items[currentItem]), func(i int) bool { return s.Questions[i].ID == q.ID })
}

func (s State) nativePeerMessageVisible(m PeerMessage, visible []bool, actor string, inboxCursor int64) bool {
	if m.To == actor && m.Seq <= inboxCursor {
		return true
	}
	ii := s.itemIndex(m.ItemID)
	return m.From == actor && ii >= 0 && visible[ii]
}

func (s State) nativeInboxLimit(currentItem int, actor string) int64 {
	p, ok := s.participant(actor)
	if !ok {
		return 0
	}
	limit := p.InboxCursor
	for _, a := range s.Attempts {
		if a.ItemID == s.Items[currentItem].ID && a.ParticipantID == actor && a.Outcome == OutcomeOpen && a.Snapshot.InboxUpTo > limit {
			limit = a.Snapshot.InboxUpTo
		}
	}
	return limit
}

func (s State) participantIndex(id string) int {
	for i, p := range s.Work.Participants {
		if p.ID == id {
			return i
		}
	}
	return -1
}

func (s State) nativeResultReadable(currentAI, resultAI int, visible []bool) bool {
	resultItem := s.itemIndex(s.Attempts[resultAI].ItemID)
	if resultItem >= 0 && visible[resultItem] && s.nativeResultVisible(currentAI, resultAI, resultItem) {
		return true
	}
	// An approved fix stands for an original visible task even when the fix itself is not an assignment of this reader.
	result := s.Attempts[resultAI].Result
	if result == nil {
		return false
	}
	for ii, shown := range visible {
		if shown {
			standing := s.standingResult(ii)
			if standing != nil && standing.AttemptID == result.AttemptID {
				return true
			}
		}
	}
	return false
}

func (s State) nativeResultVisible(currentAI, resultAI, resultItem int) bool {
	item := s.Items[resultItem]
	current := s.Items[s.itemIndex(s.Attempts[currentAI].ItemID)]
	result := s.Attempts[resultAI].Result
	if current.ReviewOf == item.ID || current.FixOf == item.ID {
		latest := s.lastResult(item.ID)
		return latest != nil && latest.AttemptID == result.AttemptID
	}
	standing := s.standingResult(resultItem)
	return standing != nil && standing.AttemptID == result.AttemptID
}

func nativeSourceVersion(source NativeSourceRecord) string {
	source.Version = ""
	return nativeReadVersion(source)
}

func nativeSourceBlocksPage(blocks []NativeTextBlock, blockIndex, byteOffset, budget int) (selected []NativeTextBlock, nextBlock, nextByte int, failure error) {
	if blockIndex < 0 || blockIndex > len(blocks) || byteOffset < 0 {
		return nil, blockIndex, byteOffset, fmt.Errorf("%w: native source cursor is outside its text", ErrInvalid)
	}
	if blockIndex == len(blocks) {
		if byteOffset != 0 {
			return nil, blockIndex, byteOffset, fmt.Errorf("%w: native source cursor is outside its text", ErrInvalid)
		}
		return nil, blockIndex, 0, nil
	}
	if byteOffset > len(blocks[blockIndex].Text) || (byteOffset < len(blocks[blockIndex].Text) && !utf8.RuneStart(blocks[blockIndex].Text[byteOffset])) {
		return nil, blockIndex, byteOffset, fmt.Errorf("%w: native source cursor splits a UTF-8 character", ErrInvalid)
	}
	var page []NativeTextBlock
	used := 0
	for blockIndex < len(blocks) && len(page) < nativeReadMaxBlocks {
		full := blocks[blockIndex]
		if full.TotalBytes == 0 {
			full.Offset, full.Text, full.Complete = 0, "", true
			page = append(page, full)
			blockIndex++
			byteOffset = 0
			continue
		}
		if byteOffset == len(full.Text) {
			blockIndex++
			byteOffset = 0
			continue
		}
		remaining := budget - used
		if remaining <= 0 {
			break
		}
		chunk, n := nativeRunePrefix(full.Text[byteOffset:], remaining)
		if n == 0 {
			if len(page) > 0 {
				break
			}
			return nil, blockIndex, byteOffset, fmt.Errorf("%w: max_bytes is too small for the next UTF-8 character", ErrInvalid)
		}
		end := byteOffset + n
		part := NativeTextBlock{
			Field: full.Field, SourceID: full.SourceID, AuthorID: full.AuthorID, Index: full.Index,
			Text: chunk, Offset: byteOffset, TotalBytes: len(full.Text), Complete: end == len(full.Text),
		}
		page = append(page, part)
		used += n
		if end == len(full.Text) {
			blockIndex++
			byteOffset = 0
		} else {
			byteOffset = end
			break
		}
	}
	if len(page) == 0 {
		return nil, blockIndex, byteOffset, fmt.Errorf("%w: max_bytes is too small for the next source field", ErrInvalid)
	}
	return page, blockIndex, byteOffset, nil
}

func nativeRunePrefix(text string, limit int) (prefix string, size int) {
	n := 0
	for n < len(text) {
		_, size := utf8.DecodeRuneInString(text[n:])
		if size == 0 || n+size > limit {
			break
		}
		n += size
	}
	return text[:n], n
}

func (s State) nativeResultPacket(actor, itemID string) (NativeResultPacketPage, []string, error) {
	ii := s.itemIndex(itemID)
	if ii < 0 {
		return NativeResultPacketPage{}, nil, fmt.Errorf("%w: part %q", ErrNotFound, itemID)
	}
	for _, pending := range s.awaitingAcceptance(actor) {
		if pending != ii {
			continue
		}
		entry, version := s.acceptancePacket(ii)
		pages := entryPages(entry, contextAcceptResultCap)
		if len(pages) == 0 {
			return NativeResultPacketPage{}, nil, fmt.Errorf("%w: acceptance packet for %q has no pages", ErrInvalidTransition, itemID)
		}
		return NativeResultPacketPage{ItemID: itemID, PacketVersion: version}, pages, nil
	}
	return NativeResultPacketPage{}, nil, fmt.Errorf("%w: part %q is not waiting for this participant's acceptance", ErrForbidden, itemID)
}
