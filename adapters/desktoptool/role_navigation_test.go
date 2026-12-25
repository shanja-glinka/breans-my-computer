package desktoptool

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestManagedRoleRequiresVerifiedMailNavigation(t *testing.T) {
	for _, tc := range []struct {
		name, bundle  string
		role, list    string
		listID, state string
		allow         bool
	}{
		{"Spam mailbox", "com.apple.mail", "treeitem", "outline", mailboxesOutlineID, "", true},
		{"message preview", "com.apple.mail", "row", "table", mailMessageListID, "", true},
		{"Spam toolbar action", "com.apple.mail", "button", "toolbar", "", "", false},
		{"Spam label outside mailbox outline", "com.apple.mail", "treeitem", "outline", "Preferences", "", false},
		{"offscreen mailbox", "com.apple.mail", "treeitem", "outline", mailboxesOutlineID, "offscreen", false},
		{"unproven Outlook action", "com.microsoft.Outlook", "treeitem", "outline", mailboxesOutlineID, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := axWindow{ID: "w-114", Title: "Spam"}
			initial := axNode{Role: tc.role, Name: "Спам", Ref: "@mail:e4", Bounds: &axBounds{Width: 100, Height: 20}, States: []string{tc.state}}
			fresh := initial
			fresh.Ref = "@fresh:e1"
			reads := func(_ context.Context, args ...string) (json.RawMessage, error) {
				switch args[0] {
				case "snapshot":
					if args[1] == "--root" {
						return json.Marshal(roleDesktopSnapshot{App: "Mail", Window: window, Tree: initial})
					}
					nativeID, err := json.Marshal(map[string]string{"kind": "ax_identifier", "value": tc.listID})
					if err != nil {
						return nil, err
					}
					list := axNode{Role: tc.list, NativeID: nativeID, Children: []axNode{fresh}}
					return json.Marshal(roleDesktopSnapshot{App: "Mail", Window: window, Complete: true, Tree: axNode{Role: "window", Children: []axNode{list}}})
				case "list-apps":
					return json.Marshal(map[string][]desktopApplication{"apps": {{PID: 517, Bundle: tc.bundle}}})
				case "list-windows":
					if !slices.Equal(args, []string{"list-windows", "--app", "Mail"}) {
						t.Fatalf("Mail snapshot was rebound outside its app: %v", args)
					}
					return json.RawMessage(`{"windows":[{"id":"w-114","title":"Spam","pid":517,"accessible":true}]}`), nil
				default:
					return nil, ErrRoleClickUnverified
				}
			}
			ref, err := verifyRoleClick(t.Context(), []string{"click", initial.Ref}, reads)
			if tc.allow && (err != nil || ref != fresh.Ref) || !tc.allow && (!errors.Is(err, ErrMailRoleClick) || ref != "") {
				t.Fatalf("authorized=%v target=%q err=%v", tc.allow, ref, err)
			}
		})
	}
}
