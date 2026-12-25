package worksession

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// ErrCodexConfigLayer refuses a worker profile start of Codex whose configuration layers cannot be read exactly, or name an MCP
// server that is neither a server of the profile nor the product's own (IMPL-059 B8 audit Assignment). The host reports it as
// worker_profile_unavailable; it never carries a value of a layer.
var ErrCodexConfigLayer = errors.New("codex configuration layer names an MCP server outside the worker profile")

const (
	// codexFolder is the folder of Codex's project layer, and codexConfigName the file of every layer Codex reads.
	codexFolder     = ".codex"
	codexConfigName = "config.toml"
	// codexManagedName is the administrator's layer of the system folder; it is read as well (Codex 0.162 reads it).
	codexManagedName = "managed_config.toml"
	// codexServersKey is the TOML key under which Codex declares its MCP servers.
	codexServersKey = "mcp_servers"
	// codexLayerLimit bounds one layer; a larger file is refused unread.
	codexLayerLimit = 256 << 10
)

// codexSystemFolder is the system folder of Codex's administrator layers, unless a launcher names another.
const codexSystemFolder = "/etc/codex"

// checkCodexConfig refuses a Codex worker launch in dir when a configuration layer that Codex loads names an MCP server, under
// any key spelling; the servers of a profile and the product's own travel in the launch arguments only. The layers are the
// project layer of the work folder and of its
// parent (the session root, which the agent also writes) and the administrator layers of the system folder. The CLI folder's
// config.toml is not read here: codexLogin rewrites it with the product keys before every start, after this check, and the root
// launcher checks the copy the CLI reads (provision.sh codex_config_guard). A layer that cannot be read exactly is refused.
func checkCodexConfig(dir, system string) error {
	if !filepath.IsAbs(dir) {
		return ErrInvalid
	}
	ctx := context.Background()
	var layers [][]byte
	for _, folder := range []string{dir, filepath.Dir(dir)} {
		raw, err := readProjectLayer(ctx, folder)
		if err != nil {
			return errors.Join(ErrCodexConfigLayer, err)
		}
		layers = append(layers, raw...)
	}
	administrator, err := readSystemLayers(ctx, system)
	if err != nil {
		return errors.Join(ErrCodexConfigLayer, err)
	}
	layers = append(layers, administrator...)
	for _, raw := range layers {
		keys, err := scanTOML(raw)
		if err != nil {
			return ErrCodexConfigLayer
		}
		if slices.ContainsFunc(keys, mentionsServers) {
			return ErrCodexConfigLayer
		}
	}
	return nil
}

// readProjectLayer returns the config.toml of folder/.codex that is present: nothing when the folder or the layer is absent.
// The folder is opened without following a link, and so is its .codex folder.
func readProjectLayer(ctx context.Context, folder string) ([][]byte, error) {
	root, err := safefile.Open(ctx, folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	sub, err := root.Subdir(ctx, codexFolder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = sub.Close() }()
	return readLayerFiles(ctx, sub, codexConfigName)
}

// readSystemLayers returns the administrator layers of the system folder that are present.
func readSystemLayers(ctx context.Context, folder string) ([][]byte, error) {
	system, err := safefile.Open(ctx, folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = system.Close() }()
	return readLayerFiles(ctx, system, codexConfigName, codexManagedName)
}

// readLayerFiles returns the named files of d that are present; an absent file is no layer.
func readLayerFiles(ctx context.Context, d *safefile.Dir, names ...string) ([][]byte, error) {
	var out [][]byte
	for _, name := range names {
		raw, err := d.Read(ctx, name, codexLayerLimit)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, nil
}

// mentionsServers reports whether a key of a layer names mcp_servers at any depth: as a table, a value, or a segment of a dotted
// key. No layer declares a server: the product and a profile declare theirs in the launch arguments, so any such key refuses.
func mentionsServers(k tomlKey) bool {
	return slices.Contains(k.path, codexServersKey)
}

// tomlKind is what a key of a TOML layer holds.
type tomlKind uint8

const (
	// tomlValue is a value that is not a table (a string, a number, a list, a date).
	tomlValue tomlKind = iota
	// tomlInline is an inline table.
	tomlInline
	// tomlTable is a table header.
	tomlTable
	// tomlArrayTable is an array-of-tables header.
	tomlArrayTable
)

// tomlKey is one key of a layer: its full path (the header it sits under included) and what it holds.
type tomlKey struct {
	path []string
	kind tomlKind
}

// errTOML reports a layer the scanner does not read exactly.
var errTOML = errors.New("codex configuration layer is not TOML the host reads exactly")

// tomlScanner reads the key paths of a TOML document, strictly: a construct it does not know is an error, never a skip. A
// value is read only to find where it ends; its text is not kept.
type tomlScanner struct {
	src  []byte
	pos  int
	keys []tomlKey
}

// scanTOML returns the keys of a TOML document, each with its full path and kind, or errTOML when the document has a form
// the scanner does not read exactly. Keys inside arrays are not configuration keys and are not returned.
func scanTOML(src []byte) ([]tomlKey, error) {
	s := &tomlScanner{src: src}
	var table []string
	for {
		s.blank()
		if s.done() {
			return s.keys, nil
		}
		if s.peek() == '[' {
			s.pos++
			kind := tomlTable
			if s.accept('[') {
				kind = tomlArrayTable
			}
			path, err := s.keyPath()
			if err != nil {
				return nil, err
			}
			if err := s.expect(']'); err != nil {
				return nil, err
			}
			if kind == tomlArrayTable {
				if err := s.expect(']'); err != nil {
					return nil, err
				}
			}
			table = path
			s.keys = append(s.keys, tomlKey{path: slices.Clone(path), kind: kind})
		} else {
			path, err := s.keyPath()
			if err != nil {
				return nil, err
			}
			if err := s.expect('='); err != nil {
				return nil, err
			}
			s.spaces()
			if err := s.value(append(slices.Clone(table), path...), true); err != nil {
				return nil, err
			}
		}
		if err := s.endLine(); err != nil {
			return nil, err
		}
	}
}

// keyPath reads a dotted key (bare or quoted segments, spaces allowed around the dots).
func (s *tomlScanner) keyPath() ([]string, error) {
	var path []string
	for {
		s.spaces()
		key, err := s.key()
		if err != nil {
			return nil, err
		}
		path = append(path, key)
		s.spaces()
		if !s.accept('.') {
			return path, nil
		}
	}
}

// key reads one key segment: a bare key, a basic string or a literal string, decoded.
func (s *tomlScanner) key() (string, error) {
	switch c := s.peek(); {
	case c == '"':
		return s.basicString()
	case c == '\'':
		return s.literalString()
	case bareKeyByte(c):
		start := s.pos
		for bareKeyByte(s.peek()) {
			s.pos++
		}
		return string(s.src[start:s.pos]), nil
	}
	return "", errTOML
}

// value reads the value of full. An inline table is recorded, and its keys with it when record is set; any other value is only
// read to its end. Keys inside an array are never recorded.
func (s *tomlScanner) value(full []string, record bool) error {
	if s.peek() == '{' {
		if record {
			s.keys = append(s.keys, tomlKey{path: full, kind: tomlInline})
		}
		return s.inline(full, record)
	}
	if record {
		s.keys = append(s.keys, tomlKey{path: full, kind: tomlValue})
	}
	return s.skipValue()
}

// inline reads an inline table whose keys sit under prefix.
func (s *tomlScanner) inline(prefix []string, record bool) error {
	s.pos++
	s.blank()
	if s.accept('}') {
		return nil
	}
	for {
		path, err := s.keyPath()
		if err != nil {
			return err
		}
		if err := s.expect('='); err != nil {
			return err
		}
		s.spaces()
		if err := s.value(append(slices.Clone(prefix), path...), record); err != nil {
			return err
		}
		s.blank()
		if !s.accept(',') {
			return s.expect('}')
		}
		s.blank()
	}
}

// skipValue reads a value that is not an inline table to its end.
func (s *tomlScanner) skipValue() error {
	switch c := s.peek(); {
	case c == '"' && s.hasPrefix(`"""`):
		return s.multiline('"')
	case c == '"':
		_, err := s.basicString()
		return err
	case c == '\'' && s.hasPrefix("'''"):
		return s.multiline('\'')
	case c == '\'':
		_, err := s.literalString()
		return err
	case c == '[':
		return s.array()
	case bareValueByte(c):
		for bareValueByte(s.peek()) {
			s.pos++
		}
		return nil
	}
	return errTOML
}

// array reads an array, its items and nested values included, to its closing bracket.
func (s *tomlScanner) array() error {
	s.pos++
	for {
		s.blank()
		if s.accept(']') {
			return nil
		}
		if err := s.value(nil, false); err != nil {
			return err
		}
		s.blank()
		if !s.accept(',') {
			return s.expect(']')
		}
	}
}

// basicString reads a single-line basic string and returns its decoded value.
func (s *tomlScanner) basicString() (string, error) {
	s.pos++
	var b strings.Builder
	for {
		switch c := s.peek(); {
		case c == 0 && s.done(), c == '\n', c == '\r':
			return "", errTOML
		case c == '"':
			s.pos++
			return b.String(), nil
		case c == '\\':
			r, err := s.escape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
		default:
			b.WriteByte(c)
			s.pos++
		}
	}
}

// literalString reads a single-line literal string.
func (s *tomlScanner) literalString() (string, error) {
	s.pos++
	start := s.pos
	for {
		switch c := s.peek(); {
		case c == 0 && s.done(), c == '\n', c == '\r':
			return "", errTOML
		case c == '\'':
			out := string(s.src[start:s.pos])
			s.pos++
			return out, nil
		}
		s.pos++
	}
}

// escape decodes one escape sequence of a basic string at the backslash.
func (s *tomlScanner) escape() (rune, error) {
	s.pos++
	c := s.peek()
	if s.done() {
		return 0, errTOML
	}
	s.pos++
	switch c {
	case 'b':
		return '\b', nil
	case 't':
		return '\t', nil
	case 'n':
		return '\n', nil
	case 'f':
		return '\f', nil
	case 'r':
		return '\r', nil
	case '"', '\\':
		return rune(c), nil
	case 'u', 'U':
		width := 4
		if c == 'U' {
			width = 8
		}
		if s.pos+width > len(s.src) {
			return 0, errTOML
		}
		v, err := strconv.ParseUint(string(s.src[s.pos:s.pos+width]), 16, 32)
		if err != nil || v > utf8.MaxRune || !utf8.ValidRune(rune(v)) {
			return 0, errTOML
		}
		s.pos += width
		return rune(v), nil
	}
	return 0, errTOML
}

// multiline skips a multi-line string opened by three bytes of quote q. Only a basic string has escapes, and a closing
// delimiter may be followed by up to two more quotes that belong to the content.
func (s *tomlScanner) multiline(q byte) error {
	s.pos += 3
	if s.hasPrefix("\r\n") {
		s.pos += 2
	} else {
		s.accept('\n')
	}
	closing := bytes.Repeat([]byte{q}, 3)
	for !s.done() {
		c := s.src[s.pos]
		switch {
		case c == '\\' && q == '"':
			s.pos += 2
		case bytes.HasPrefix(s.src[s.pos:], closing):
			n := 3
			for n < 5 && s.pos+n < len(s.src) && s.src[s.pos+n] == q {
				n++
			}
			s.pos += n
			return nil
		default:
			s.pos++
		}
	}
	return errTOML
}

// blank skips spaces, tabs, line ends and comments.
func (s *tomlScanner) blank() {
	for !s.done() {
		switch s.src[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		case '#':
			for !s.done() && s.src[s.pos] != '\n' {
				s.pos++
			}
		default:
			return
		}
	}
}

// spaces skips spaces and tabs.
func (s *tomlScanner) spaces() {
	for !s.done() && (s.src[s.pos] == ' ' || s.src[s.pos] == '\t') {
		s.pos++
	}
}

// endLine ends a statement: spaces, an optional comment, then a line end or the end of the layer.
func (s *tomlScanner) endLine() error {
	s.spaces()
	if s.accept('#') {
		for !s.done() && s.src[s.pos] != '\n' {
			s.pos++
		}
	}
	if s.done() || s.accept('\n') {
		return nil
	}
	if s.hasPrefix("\r\n") {
		s.pos += 2
		return nil
	}
	return errTOML
}

// expect consumes c or reports the layer unreadable.
func (s *tomlScanner) expect(c byte) error {
	if !s.accept(c) {
		return errTOML
	}
	return nil
}

// accept consumes c when it is the next byte.
func (s *tomlScanner) accept(c byte) bool {
	if !s.done() && s.src[s.pos] == c {
		s.pos++
		return true
	}
	return false
}

// hasPrefix reports whether the unread text starts with p.
func (s *tomlScanner) hasPrefix(p string) bool {
	return bytes.HasPrefix(s.src[s.pos:], []byte(p))
}

// peek returns the next byte, or zero at the end.
func (s *tomlScanner) peek() byte {
	if s.done() {
		return 0
	}
	return s.src[s.pos]
}

// done reports the end of the layer.
func (s *tomlScanner) done() bool { return s.pos >= len(s.src) }

// bareKeyByte reports a byte of a bare key.
func bareKeyByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// bareValueByte reports a byte of a bare value: a number, a boolean, a date or an infinity.
func bareValueByte(c byte) bool {
	return bareKeyByte(c) || c == '+' || c == '.' || c == ':'
}
