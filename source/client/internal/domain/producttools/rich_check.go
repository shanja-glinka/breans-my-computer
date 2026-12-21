package producttools

// OpRichCheck is the name of the tool with which every agent of the product checks the look of its message before it sends it
// (D-183 item 5, specification 09 section 5). It is not an operation of [Call]: it reads nothing of the product, writes nothing
// and needs no authority, so the MCP server answers it itself and it never reaches the origin, the read budget or the journal of
// reads.
const OpRichCheck = "rich_check"

// RichCheckPolicy names the tool policy of a turn that has no product catalogue and one tool, [OpRichCheck]: the turns of the
// pool-setup cooperator, the role author and the reviewer of Work, which write a message (a reply, a proposal, a verdict) and
// read nothing of the product (D-183 item 5). It is a policy of the dispatch envelope next to [Catalog] and "none"; the host
// serves the one tool from a listener of its own, and no read ever reaches an origin under it.
const RichCheckPolicy = "rich-check-v1"

// RichCheckFeature is the executor feature a host announces when it serves [RichCheckPolicy] (it can start the check-only listener). A
// host released before D-183 does not announce it and refuses the policy unsent (tools_not_allowed), so the Orchestrator hands such a host
// the policy such a turn had before D-183, "none", and the turn runs without the check instead of failing (IMPL-078 debt). It is no capability
// a grant or a role can name.
const RichCheckFeature = "rich_check_v1"

// MaxRichChecks bounds the calls of the check one server of one attempt (or one session) answers: the check is cheap, but an
// agent that loops on it must be stopped as it is on the reads ([MaxCalls]).
const MaxRichChecks = 64

// MaxRichCheckArgsBytes bounds the arguments of one call of the check, the JSON framing and escapes included: a reply of 16000
// characters of any script and a window of the largest specification (16 KiB) fit with room. The source of a message is
// bounded again by the parser (conversation.MaxContentSourceBytes), which refuses a longer one with its own reason.
const MaxRichCheckArgsBytes = 128 << 10
