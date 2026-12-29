package redact

import "encoding/base64"

// An encoded credential can include a username or other bytes on either side
// of the value. Search decoded bytes once, without recursively decoding them.
// Each window retains enough input for a full encoded form and a partial quartet.
type tokenScan struct {
	match              func([]byte) bool
	emit               func(span) bool
	window             int
	token, decoded     []byte
	start, end, offset int
	hit                bool
}

func scanTokens(raw []byte, longest int, match func([]byte) bool, emit func(span) bool) bool {
	s := newTokenScan(longest, match, emit)
	return s.feed(raw) || s.finish()
}

func newTokenScan(longest int, match func([]byte) bool, emit func(span) bool) tokenScan {
	return tokenScan{match: match, emit: emit, window: base64.StdEncoding.EncodedLen(longest) + 4}
}

func (s *tokenScan) feed(raw []byte) bool {
	for _, c := range raw {
		s.offset++
		switch {
		case c == '\r' || c == '\n':
			continue
		case c == '-':
			c = '+'
		case c == '_':
			c = '/'
		case c == '+' || c == '/' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
		case c == '=' && s.end != 0:
			s.end = s.offset
			if s.finish() {
				return true
			}
			continue
		default:
			if s.finish() {
				return true
			}
			continue
		}
		if s.end == 0 {
			s.start = s.offset - 1
		}
		s.end = s.offset
		if s.hit {
			continue
		}
		s.token = append(s.token, c)
		if len(s.token) == 2*s.window {
			s.hit = s.matches()
			if s.hit && s.emit == nil {
				return true
			}
			s.token = s.token[:copy(s.token, s.token[s.window:])]
		}
	}
	return false
}

func (s *tokenScan) finish() bool {
	if s.end != 0 && (s.hit || s.matches()) && (s.emit == nil || s.emit(span{s.start, s.end})) {
		return true
	}
	s.token = s.token[:0]
	s.end, s.hit = 0, false
	return false
}

func (s *tokenScan) matches() bool {
	// Path separators, preceding lines and other adjacent text can be
	// alphabet characters. Four quartet alignments cover any such prefix.
	for i := 0; i < 4 && i < len(s.token); i++ {
		src := s.token[i:]
		if len(src)%4 == 1 {
			src = src[:len(src)-1]
		}
		var err error
		s.decoded, err = base64.RawStdEncoding.AppendDecode(s.decoded[:0], src)
		if err == nil && s.match(s.decoded) {
			return true
		}
	}
	return false
}
