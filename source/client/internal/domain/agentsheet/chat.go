package agentsheet

// CheckChat is [Check] for a window of a personal chat: besides the blocks of a Work window it takes a login block ([KindQRLogin])
// and a secret question ([TypeSecret]), which only a window with a login block may carry.
func CheckChat(value any, sourceBytes int) (Sheet, []Problem) {
	root, ok := value.(map[string]any)
	if !ok {
		return Sheet{}, []Problem{{Code: CodeNotObject}}
	}
	if sourceBytes > MaxSpecBytes {
		return Sheet{}, []Problem{{Code: CodeTooLarge, Limit: MaxSpecBytes}}
	}
	return buildScope(root, true)
}

// ReadChat is [Read] for a window of a personal chat: the same size bound and rules, with the login block and the secret question
// of [CheckChat] allowed.
func ReadChat(source []byte) (Sheet, []Problem) {
	if len(source) > MaxSpecBytes {
		return Sheet{}, []Problem{{Code: CodeTooLarge, Limit: MaxSpecBytes}}
	}
	value, problems := decode(source)
	if problems != nil {
		return Sheet{}, problems
	}
	return CheckChat(value, len(source))
}

// ReadChatStored is [ReadStored] for a window of a personal chat: the canonical text a chat message keeps, read back with the
// rules of [ReadChat].
func ReadChatStored(source []byte) (Sheet, []Problem) {
	if len(source) > MaxStoredBytes {
		return Sheet{}, []Problem{{Code: CodeTooLarge, Limit: MaxStoredBytes}}
	}
	value, problems := decode(source)
	if problems != nil {
		return Sheet{}, problems
	}
	root, ok := value.(map[string]any)
	if !ok {
		return Sheet{}, []Problem{{Code: CodeNotObject}}
	}
	return buildScope(root, true)
}

// Private reports whether the window asks for something only the owner's own computer may take: a login block or a secret question.
// The messenger shows such a window in the personal chat alone.
func (s Sheet) Private() bool {
	for _, b := range s.Blocks {
		if b.Kind == KindQRLogin || b.Type == TypeSecret {
			return true
		}
	}
	return false
}

// readLogin reads a login block: its handle is required and takes the rules of an id; it has no text and no question.
func (r *reader) readLogin(m map[string]any, path string) (Block, bool) {
	id, has := r.readText(m, "login_id", path+".login_id", MaxLoginIDRunes, true)
	if has && !validID(id) {
		r.add(CodeBadID, path+".login_id", 0)
	}
	if !has {
		return Block{}, false
	}
	return Block{Kind: KindQRLogin, LoginID: id}, true
}
