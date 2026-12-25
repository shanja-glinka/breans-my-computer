package workbridgev1

// PayloadProjectPortfolio carries numeric ledger facts and closed state labels from a D-212 project.
// It contains no request or question text, evidence, identities or file references.
type PayloadProjectPortfolio struct {
	Version           int64                  `json:"version"`
	LastProgressMs    int64                  `json:"lastProgressMs,omitempty"`
	LastReviewMs      int64                  `json:"lastReviewMs,omitempty"`
	NoticeRetryMs     int64                  `json:"noticeRetryMs,omitempty"`
	Mode              string                 `json:"mode"`
	State             string                 `json:"state"`
	Delivery          string                 `json:"deliveryRequired,omitempty"`
	Requested         int                    `json:"requested"`
	OwnerRequests     int                    `json:"ownerRequests"`
	Planned           int                    `json:"planned"`
	Verified          int                    `json:"independentlyVerified"`
	Blocked           int                    `json:"blocked"`
	NeedsOwner        int                    `json:"needsOwner"`
	DeliveryConfirmed int                    `json:"deliveryConfirmed"`
	Facts             []ProjectPortfolioFact `json:"facts,omitempty"`
	FactsTruncated    bool                   `json:"factsTruncated,omitempty"`
	// CoordinatorUnavailable reports exhausted coordinator notice attempts pending owner action.
	CoordinatorUnavailable bool `json:"coordinatorUnavailable,omitempty"`
}

// ProjectPortfolioFact names a planning page or delivery group in the same journal publication.
// Priority and reasons are closed metadata derived from the ledger and active waits.
type ProjectPortfolioFact struct {
	Source        string `json:"source"`
	Number        int    `json:"number"`
	Requests      int    `json:"requests"`
	Priority      int    `json:"priority"`
	Blocker       string `json:"blocker,omitempty"`
	OwnerDecision string `json:"ownerDecision,omitempty"`
}
