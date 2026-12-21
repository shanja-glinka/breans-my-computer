package wire

// ProviderBounds keeps product credits, provider tokens, money and elapsed time
// in separate units. An exact monetary bound requires a supported runtime,
// explicit currency and a validated estimate; it is never inferred from credits.
// This DTO contains no credentials and carries no authorization behavior.
type ProviderBounds struct {
	Microcredits    int64  `json:"microcredits"`
	MoneyMicrounits *int64 `json:"moneyMicrounits"`
	Currency        string `json:"currency"`
	InputTokens     int64  `json:"inputTokens"`
	OutputTokens    int64  `json:"outputTokens"`
	MaxInputBytes   int64  `json:"maxInputBytes"`
	DurationMS      int64  `json:"durationMs"`
	Exact           bool   `json:"exact"`
}

// ProviderRoute names one candidate approved by the origin's authoritative
// connection/grant policy. Every generation is independent. Principal identity
// and credential version must match the selected host inventory; a route grants
// neither access to plaintext credentials nor permission to substitute a host,
// provider, account, model or runtime. The selected copy is bound to the attempt.
type ProviderRoute struct {
	ConnectionID         string `json:"connectionId"`
	ConnectionGeneration int64  `json:"connectionGeneration"`
	GrantID              string `json:"grantId"`
	GrantGeneration      int64  `json:"grantGeneration"`
	PolicyID             string `json:"policyId"`
	PolicyRevision       int64  `json:"policyRevision"`
	CredentialOwnerID    string `json:"credentialOwnerId"`
	CredentialGeneration int64  `json:"credentialGeneration"`
	PrincipalID          string `json:"principalId"`
	CredentialVersion    string `json:"credentialVersion"`
	Provider             string `json:"provider"`
	AuthKind             string `json:"authKind"`
	Executor             string `json:"executor"`
	Model                string `json:"model"`
	CapabilityRevision   int64  `json:"capabilityRevision"`
}

// ProviderRuntime is the canonical executor/model/effort chosen by Core for
// this run. PolicyVersion distinguishes new authority from pre-policy queued
// snapshots; an older version cannot grant Frontier or expanded effort.
type ProviderRuntime struct {
	PolicyVersion             int    `json:"policyVersion"`
	Executor                  string `json:"executor"`
	Model                     string `json:"model"`
	Effort                    string `json:"effort"`
	ResolutionReason          string `json:"resolutionReason,omitempty"`
	PersonalRuntimeAuthorized bool   `json:"personalRuntimeAuthorized,omitempty"`
}

// ProviderAuthority is the immutable origin-resolved funding and route snapshot
// of one intent. Requester, product payer and credential owner remain separate.
// AllowedRoutes is filtered before balancing, then the selected route is checked
// again before disclosing the input and acknowledging dispatch. This historical
// snapshot alone never grants a new send after revocation. SpecDigest binds its
// fields and the input manifest; ContextManifestDigest is not a native handle.
type ProviderAuthority struct {
	// Runtime binds the exact CLI runtime to this signed, origin-resolved authority.
	Runtime                  *ProviderRuntime `json:"runtime,omitempty"`
	Origin                   string           `json:"origin"`
	ContainerID              string           `json:"containerId"`
	IntentID                 string           `json:"intentId"`
	SubjectID                string           `json:"subjectId"`
	RequesterID              string           `json:"requesterId"`
	BudgetOwnerID            string           `json:"budgetOwnerId"`
	AgentID                  string           `json:"agentId"`
	BehaviorVersion          int64            `json:"behaviorVersion"`
	FundingPlanID            string           `json:"fundingPlanId"`
	FundingRevision          int64            `json:"fundingRevision"`
	FundingEntryID           string           `json:"fundingEntryId,omitempty"`
	FundingEntryDigest       string           `json:"fundingEntryDigest,omitempty"`
	FundingPlanDigest        string           `json:"fundingPlanDigest,omitempty"`
	PersonalHostID           string           `json:"personalHostId,omitempty"`
	PersonalWorkerGeneration int64            `json:"personalWorkerGeneration,omitempty"`
	// WorkspaceMode and GrantedCapabilities are the Work grant of a core_work run (D-113). Both are part of the signed
	// authority and of the spec digest; both are omitted when empty so a run without Work keeps its digest.
	WorkspaceMode         string          `json:"workspaceMode,omitempty"`
	GrantedCapabilities   []string        `json:"grantedCapabilities,omitempty"`
	RootOperationID       string          `json:"rootOperationId"`
	WorkClass             string          `json:"workClass"`
	ContextRevisionID     string          `json:"contextRevisionId"`
	ContextManifestDigest string          `json:"contextManifestDigest"`
	VisibilityEpoch       int64           `json:"visibilityEpoch"`
	Bounds                ProviderBounds  `json:"bounds"`
	AllowedRoutes         []ProviderRoute `json:"allowedRoutes"`
}
