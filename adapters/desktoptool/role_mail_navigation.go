package desktoptool

import (
	"context"
	"encoding/json"
)

const (
	mailboxesOutlineID = "MailboxesOutlineView"
	mailMessageListID  = "Mail.messageList"
)

func hasAXIdentifier(node axNode, expected string) bool {
	var id struct{ Kind, Value string }
	return json.Unmarshal(node.NativeID, &id) == nil && id.Kind == "ax_identifier" && id.Value == expected
}

func verifyMailRoleRoute(ctx context.Context, observe roleDesktopObservation, target roleDesktopSnapshot, bundle string) (string, error) {
	control := target.Tree
	// Apple Mail exposes separate native identifiers for mailbox navigation and message preview.
	// A toolbar control with the same label can move messages into that mailbox.
	if bundle != "com.apple.mail" || !usableAXBounds(control.Bounds) || !actionableAXNode(control) ||
		(control.Role != "treeitem" && control.Role != "cell" && control.Role != "row") {
		return "", ErrMailRoleClick
	}
	current, ok := readRoleClickWindow(ctx, observe, target)
	if !ok {
		return "", ErrMailRoleClick
	}
	var matches []string
	var visit func(node, parent axNode, inMailboxList, inMessageList bool)
	visit = func(node, parent axNode, inMailboxList, inMessageList bool) {
		folder := inMailboxList &&
			(node.Role == "treeitem" || (node.Role == "cell" && parent.Role == "treeitem"))
		preview := inMessageList && node.Role == "row"
		if (folder || preview) && node.Role == control.Role && node.Name == control.Name && node.Bounds != nil &&
			*node.Bounds == *control.Bounds && actionableAXNode(node) {
			matches = append(matches, node.Ref)
		}
		if node.Role == "outline" || node.Role == "table" {
			inMailboxList = node.Role == "outline" && hasAXIdentifier(node, mailboxesOutlineID)
			inMessageList = node.Role == "table" && hasAXIdentifier(node, mailMessageListID)
		}
		for _, child := range node.Children {
			visit(child, node, inMailboxList, inMessageList)
		}
	}
	visit(current.Tree, axNode{}, false, false)
	if len(matches) != 1 {
		return "", ErrMailRoleClick
	}
	return matches[0], nil
}
