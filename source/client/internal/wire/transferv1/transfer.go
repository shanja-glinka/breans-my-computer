package transferv1

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	// RouteClass is the route class of the archive routes. A proof of another route class never
	// authorizes an archive.
	RouteClass = "worker-transfer-v1"

	// ItemPathPrefix is the base of the archive routes. The item segment carries the item id and the
	// action: "<item>:upload" for POST, "<item>:download" for GET.
	ItemPathPrefix = "/internal/v1/transfers/"

	// UploadSuffix is the action of the item segment of an upload.
	UploadSuffix = ":upload"

	// DownloadSuffix is the action of the item segment of a download.
	DownloadSuffix = ":download"

	// hashHexLength is the length of a lowercase hex SHA-256 digest, which is also the length of an item id.
	hashHexLength = 64
)

// Proof is an archive request whose proof was verified: the host that proved it, whether the shared family
// proved it, and the transfer claims it signed. The body is not part of it.
type Proof struct {
	Host   string
	Shared bool
	Claims Claims
}

// Claims are the transfer fields signed with an archive request, next to the machine claims of the
// route. Size and SHA256 describe the archive, for an upload and for a download alike. Fence and
// CommandID name the host command that carries the item, so a retried or stale command never moves
// an archive.
type Claims struct {
	TransferID string `json:"transferId"`
	ItemID     string `json:"itemId"`
	CommandID  string `json:"commandId"`
	Fence      int64  `json:"fence"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
}

// ItemID is the route id of one item of a transfer: 64 lowercase hex of SHA256(kind + "\x00" + ref).
// kind is the database and wire kind, "binding" or "work_session"; ref is the binding id or the
// effective workspace key of the work session. One id per kind and ref keeps the names of the
// archive files short and free of collisions between kinds.
func ItemID(kind, ref string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + ref))
	return hex.EncodeToString(sum[:])
}

// ValidItemID reports whether id has the shape of an item id: a [ValidDigest].
func ValidItemID(id string) bool { return ValidDigest(id) }

// ValidDigest reports whether s is a lowercase hex SHA-256 digest: 64 characters from 0-9 and a-f.
func ValidDigest(s string) bool {
	if len(s) != hashHexLength {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// UploadPath is the path of the upload of one item of a transfer.
func UploadPath(transferID, itemID string) string {
	return ItemPathPrefix + transferID + "/items/" + itemID + UploadSuffix
}

// DownloadPath is the path of the download of one item of a transfer.
func DownloadPath(transferID, itemID string) string {
	return ItemPathPrefix + transferID + "/items/" + itemID + DownloadSuffix
}
