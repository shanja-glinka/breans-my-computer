package wire

// PlatformSchedule carries the originating commission grant on the signed
// Messenger funding and reservation requests to Core.
type PlatformSchedule struct {
	CommissionID string `json:"commissionId"`
	GrantVersion int64  `json:"grantVersion"`
}
