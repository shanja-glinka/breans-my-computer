package desktoptool

import (
	"encoding/json"
	"regexp"
)

// savedAXRef matches an element reference of the desktop tool, such as @s1:e4.
var savedAXRef = regexp.MustCompile(`^@[a-zA-Z0-9_-]+:e\d+$`)

// savedDesktopWindow matches a window identifier of the desktop tool, such as w-100.
var savedDesktopWindow = regexp.MustCompile(`^w-\d{1,20}$`)

// axWindow is one window of a running application as the desktop tool reports it.
type axWindow struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	PID        int    `json:"pid"`
	Accessible bool   `json:"accessible"`
}

// axNode is one element of an accessibility tree with the role, name, native identifier and bounds that the checks read.
type axNode struct {
	Role, Name string
	Ref        string          `json:"ref_id"`
	NativeID   json.RawMessage `json:"native_id"`
	Value      *string
	States     []string
	Children   []axNode
	Bounds     *axBounds
}

// axBounds is the frame of an accessibility element.
type axBounds struct{ X, Y, Width, Height float64 }
