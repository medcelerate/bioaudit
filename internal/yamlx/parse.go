// Package yamlx is a small, strict, dependency-free parser for the subset of
// YAML used by bioaudit spec files (tool.yaml, dataset.yaml, rule packs).
//
// Supported: block maps and lists, flow lists [a, b] and maps {a: 1},
// plain/single/double-quoted scalars, block scalars (| and >, with - / +
// chomping), comments, and a leading "---". Not supported (reported as clear
// errors): anchors, aliases, tags, multi-document streams.
//
// Two deliberate usability choices differ from full YAML:
//   - Scalars keep their original text, so `version: 1.10` decodes into a
//     string field as "1.10" (not "1.1").
//   - A value starting with "{{" is a plain string (template), not a flow map.
package yamlx

import (
	"fmt"
	"strings"
)

// Kind is the type of a Node.
type Kind int

const (
	NullNode Kind = iota
	ScalarNode
	MapNode
	SeqNode
)

func (k Kind) String() string {
	return [...]string{"null", "scalar", "map", "list"}[k]
}

// Node is a parsed YAML value.
type Node struct {
	Kind   Kind
	Value  string // scalar text
	Quoted bool   // scalar was quoted or a block scalar (always a string)
	Keys   []string
	Map    map[string]*Node
	Items  []*Node
	Line   int
}

// Get returns the child of a map node, or nil.
func (n *Node) Get(key string) *Node {
	if n == nil || n.Kind != MapNode {
		return nil
	}
	return n.Map[key]
}

// Error is a parse or decode error with a file position.
type Error struct {
	File string
	Line int
	Msg  string
}

func (e *Error) Error() string {
	if e.File == "" {
		return fmt.Sprintf("line %d: %s", e.Line, e.Msg)
	}
	return fmt.Sprintf("%s:%d: %s", e.File, e.Line, e.Msg)
}

type srcLine struct {
	num    int
	raw    string
	indent int
	text   string // comment-stripped, trimmed right, without indentation
}

type parser struct {
	file  string
	lines []srcLine
	pos   int
}

// Parse parses YAML source. file is used only in error messages.
func Parse(file string, data []byte) (*Node, error) {
	p := &parser{file: file}
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	for i, raw := range strings.Split(src, "\n") {
		ind := 0
		for ind < len(raw) && raw[ind] == ' ' {
			ind++
		}
		if ind < len(raw) && raw[ind] == '\t' {
			// tabs are only a problem if the line has content
			if strings.TrimSpace(raw) != "" && !strings.HasPrefix(strings.TrimSpace(raw), "#") {
				return nil, &Error{file, i + 1, "tab used for indentation; use spaces"}
			}
		}
		text := strings.TrimRight(stripComment(raw[ind:]), " \t")
		p.lines = append(p.lines, srcLine{num: i + 1, raw: raw, indent: ind, text: text})
	}
	p.skip()
	if p.pos < len(p.lines) && p.lines[p.pos].text == "---" {
		p.pos++
		p.skip()
	}
	if p.pos >= len(p.lines) {
		return &Node{Kind: NullNode}, nil
	}
	n, err := p.parseBlock(p.lines[p.pos].indent)
	if err != nil {
		return nil, err
	}
	p.skip()
	if p.pos < len(p.lines) {
		l := p.lines[p.pos]
		if l.text == "---" {
			return nil, p.errf(l, "multiple documents are not supported")
		}
		return nil, p.errf(l, "unexpected content (check indentation)")
	}
	return n, nil
}

func (p *parser) errf(l srcLine, format string, a ...any) error {
	return &Error{p.file, l.num, fmt.Sprintf(format, a...)}
}

// skip advances past blank and comment-only lines.
func (p *parser) skip() {
	for p.pos < len(p.lines) && p.lines[p.pos].text == "" {
		p.pos++
	}
}

// stripComment removes a trailing comment, respecting quotes.
func stripComment(s string) string {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && inD:
			i++
		case c == '\'' && !inD:
			inS = !inS
		case c == '"' && !inS:
			inD = !inD
		case c == '#' && !inS && !inD && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i]
		}
	}
	return s
}

func isDash(text string) bool { return text == "-" || strings.HasPrefix(text, "- ") }

func (p *parser) parseBlock(indent int) (*Node, error) {
	p.skip()
	l := p.lines[p.pos]
	for _, bad := range []string{"&", "*", "!"} {
		if strings.HasPrefix(l.text, bad) {
			return nil, p.errf(l, "anchors, aliases and tags (%s) are not supported", bad)
		}
	}
	if isDash(l.text) {
		return p.parseSeq(indent)
	}
	return p.parseMap(indent)
}

func (p *parser) parseSeq(indent int) (*Node, error) {
	n := &Node{Kind: SeqNode, Line: p.lines[p.pos].num}
	for {
		p.skip()
		if p.pos >= len(p.lines) {
			break
		}
		l := p.lines[p.pos]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, p.errf(l, "unexpected indentation inside list")
		}
		if !isDash(l.text) {
			break
		}
		rest := strings.TrimLeft(l.text[1:], " ")
		switch {
		case rest == "":
			p.pos++
			p.skip()
			if p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
				item, err := p.parseBlock(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				n.Items = append(n.Items, item)
			} else {
				n.Items = append(n.Items, &Node{Kind: NullNode, Line: l.num})
			}
		case isDash(rest) || looksLikeMapEntry(rest):
			// "- key: value" (or nested "- - x"): re-anchor this line at the
			// column of rest and parse a block there.
			col := l.indent + (len(l.text) - len(rest))
			p.lines[p.pos].indent = col
			p.lines[p.pos].text = rest
			item, err := p.parseBlock(col)
			if err != nil {
				return nil, err
			}
			n.Items = append(n.Items, item)
		default:
			item, err := p.parseInline(l, rest, indent)
			if err != nil {
				return nil, err
			}
			n.Items = append(n.Items, item)
		}
	}
	return n, nil
}

// splitKey splits "key: value" at the first ": " (or trailing ":") outside
// quotes and flow brackets. ok is false if the text is not a map entry.
func splitKey(text string) (key, value string, ok bool) {
	if text == "" {
		return "", "", false
	}
	if text[0] == '"' || text[0] == '\'' {
		q := text[0]
		for i := 1; i < len(text); i++ {
			if text[i] == '\\' && q == '"' {
				i++
				continue
			}
			if text[i] == q {
				if q == '\'' && i+1 < len(text) && text[i+1] == '\'' {
					i++
					continue
				}
				after := text[i+1:]
				if after == ":" || strings.HasPrefix(after, ": ") {
					k, err := unquote(text[:i+1])
					if err != nil {
						return "", "", false
					}
					return k, strings.TrimSpace(strings.TrimPrefix(after, ":")), true
				}
				return "", "", false
			}
		}
		return "", "", false
	}
	if text[0] == '[' || text[0] == '{' {
		return "", "", false
	}
	for i := 0; i < len(text); i++ {
		if text[i] == ':' && (i == len(text)-1 || text[i+1] == ' ') {
			return strings.TrimSpace(text[:i]), strings.TrimSpace(text[i+1:]), true
		}
	}
	return "", "", false
}

func looksLikeMapEntry(text string) bool {
	_, _, ok := splitKey(text)
	return ok
}

func (p *parser) parseMap(indent int) (*Node, error) {
	n := &Node{Kind: MapNode, Map: map[string]*Node{}, Line: p.lines[p.pos].num}
	for {
		p.skip()
		if p.pos >= len(p.lines) {
			break
		}
		l := p.lines[p.pos]
		if l.indent < indent {
			break
		}
		if l.indent > indent {
			return nil, p.errf(l, "unexpected indentation (expected %d spaces, found %d)", indent, l.indent)
		}
		if isDash(l.text) {
			// A list at the same indentation as its parent key is handled by
			// the key; reaching one here means a list inside a map.
			return nil, p.errf(l, "unexpected list item; did you forget a key or indentation?")
		}
		key, val, ok := splitKey(l.text)
		if !ok {
			return nil, p.errf(l, "expected \"key: value\", got %q", l.text)
		}
		if key == "" {
			return nil, p.errf(l, "empty key")
		}
		if _, dup := n.Map[key]; dup {
			return nil, p.errf(l, "duplicate key %q", key)
		}
		var child *Node
		if val == "" {
			p.pos++
			p.skip()
			switch {
			case p.pos < len(p.lines) && p.lines[p.pos].indent > indent:
				c, err := p.parseBlock(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				child = c
			case p.pos < len(p.lines) && p.lines[p.pos].indent == indent && isDash(p.lines[p.pos].text):
				c, err := p.parseSeq(indent)
				if err != nil {
					return nil, err
				}
				child = c
			default:
				child = &Node{Kind: NullNode, Line: l.num}
			}
		} else {
			c, err := p.parseInline(l, val, indent)
			if err != nil {
				return nil, err
			}
			child = c
		}
		n.Keys = append(n.Keys, key)
		n.Map[key] = child
	}
	return n, nil
}

// parseInline parses a value that starts on the current line and advances
// past it (and past a block scalar body, if any).
func (p *parser) parseInline(l srcLine, val string, parentIndent int) (*Node, error) {
	if strings.HasPrefix(val, "|") || strings.HasPrefix(val, ">") {
		return p.parseBlockScalar(l, val, parentIndent)
	}
	p.pos++
	for _, bad := range []string{"&", "*", "!"} {
		if strings.HasPrefix(val, bad) {
			return nil, p.errf(l, "anchors, aliases and tags (%s) are not supported", bad)
		}
	}
	if (val[0] == '[' || val[0] == '{') && !strings.HasPrefix(val, "{{") {
		f := &flow{s: val, line: l.num, file: p.file}
		node, err := f.value()
		if err != nil {
			return nil, err
		}
		f.ws()
		if f.i != len(f.s) {
			return nil, p.errf(l, "unexpected text after flow value: %q", f.s[f.i:])
		}
		return node, nil
	}
	// multi-line plain scalar: more-indented continuation lines are folded
	// with spaces (common in CWL `doc:` fields)
	if val[0] != '"' && val[0] != '\'' {
		for {
			save := p.pos
			p.skip()
			if p.pos >= len(p.lines) {
				p.pos = save
				break
			}
			nl := p.lines[p.pos]
			if p.pos != save && p.pos > save && blankBetween(p, save, p.pos) {
				p.pos = save // a blank line ends the scalar
				break
			}
			if nl.indent <= parentIndent || isDash(nl.text) || looksLikeMapEntry(nl.text) {
				p.pos = save
				break
			}
			val += " " + strings.TrimSpace(nl.text)
			p.pos++
		}
	}
	return scalar(val, l.num, p.file)
}

func blankBetween(p *parser, from, to int) bool {
	for i := from; i < to; i++ {
		if strings.TrimSpace(p.lines[i].raw) == "" {
			return true
		}
	}
	return false
}

func scalar(val string, line int, file string) (*Node, error) {
	if val[0] == '"' || val[0] == '\'' {
		s, err := unquote(val)
		if err != nil {
			return nil, &Error{file, line, err.Error()}
		}
		return &Node{Kind: ScalarNode, Value: s, Quoted: true, Line: line}, nil
	}
	if val == "~" || val == "null" || val == "Null" || val == "NULL" {
		return &Node{Kind: NullNode, Line: line}, nil
	}
	return &Node{Kind: ScalarNode, Value: val, Line: line}, nil
}

func unquote(s string) (string, error) {
	if len(s) < 2 || s[len(s)-1] != s[0] {
		return "", fmt.Errorf("unterminated quoted string %s", s)
	}
	body := s[1 : len(s)-1]
	if s[0] == '\'' {
		return strings.ReplaceAll(body, "''", "'"), nil
	}
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(body) {
			return "", fmt.Errorf("dangling backslash in %s", s)
		}
		switch body[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '0':
			b.WriteByte(0)
		case '\\', '"', '/':
			b.WriteByte(body[i])
		default:
			// Keep unknown escapes verbatim (handy for regexes like "\d").
			b.WriteByte('\\')
			b.WriteByte(body[i])
		}
	}
	return b.String(), nil
}

func (p *parser) parseBlockScalar(l srcLine, header string, parentIndent int) (*Node, error) {
	folded := header[0] == '>'
	chomp := byte(0)
	for _, c := range header[1:] {
		switch c {
		case '-', '+':
			chomp = byte(c)
		case ' ':
		default:
			return nil, p.errf(l, "unsupported block scalar header %q", header)
		}
	}
	p.pos++
	var body []string
	contentIndent := -1
	for p.pos < len(p.lines) {
		r := p.lines[p.pos].raw
		if strings.TrimSpace(r) == "" {
			body = append(body, "")
			p.pos++
			continue
		}
		ind := len(r) - len(strings.TrimLeft(r, " "))
		if ind <= parentIndent {
			break
		}
		if contentIndent < 0 {
			contentIndent = ind
		}
		if ind < contentIndent {
			break
		}
		body = append(body, r[contentIndent:])
		p.pos++
	}
	// trailing blank lines
	trail := 0
	for len(body) > 0 && body[len(body)-1] == "" {
		body = body[:len(body)-1]
		trail++
	}
	// Leave trailing blank lines for the structural parser (they are blank).
	var text string
	if folded {
		var b strings.Builder
		for i, s := range body {
			if i > 0 {
				if s == "" || body[i-1] == "" {
					b.WriteString("\n")
				} else {
					b.WriteString(" ")
				}
			}
			b.WriteString(s)
		}
		text = b.String()
	} else {
		text = strings.Join(body, "\n")
	}
	switch chomp {
	case '-':
	case '+':
		text += strings.Repeat("\n", trail+1)
	default:
		if text != "" {
			text += "\n"
		}
	}
	return &Node{Kind: ScalarNode, Value: text, Quoted: true, Line: l.num}, nil
}

// flow parses [..] and {..} values.
type flow struct {
	s    string
	i    int
	line int
	file string
}

func (f *flow) ws() {
	for f.i < len(f.s) && (f.s[f.i] == ' ' || f.s[f.i] == '\t') {
		f.i++
	}
}

func (f *flow) err(msg string) error { return &Error{f.file, f.line, msg} }

func (f *flow) value() (*Node, error) {
	f.ws()
	if f.i >= len(f.s) {
		return nil, f.err("unexpected end of flow value")
	}
	switch f.s[f.i] {
	case '[':
		f.i++
		n := &Node{Kind: SeqNode, Line: f.line}
		f.ws()
		if f.i < len(f.s) && f.s[f.i] == ']' {
			f.i++
			return n, nil
		}
		for {
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			n.Items = append(n.Items, v)
			f.ws()
			if f.i >= len(f.s) {
				return nil, f.err("unterminated [ list")
			}
			if f.s[f.i] == ',' {
				f.i++
				f.ws()
				if f.i < len(f.s) && f.s[f.i] == ']' { // trailing comma
					f.i++
					return n, nil
				}
				continue
			}
			if f.s[f.i] == ']' {
				f.i++
				return n, nil
			}
			return nil, f.err(fmt.Sprintf("expected , or ] in list, found %q", f.s[f.i:]))
		}
	case '{':
		f.i++
		n := &Node{Kind: MapNode, Map: map[string]*Node{}, Line: f.line}
		f.ws()
		if f.i < len(f.s) && f.s[f.i] == '}' {
			f.i++
			return n, nil
		}
		for {
			kn, err := f.atom(true)
			if err != nil {
				return nil, err
			}
			f.ws()
			if f.i >= len(f.s) || f.s[f.i] != ':' {
				return nil, f.err("expected : after key in {map}")
			}
			f.i++
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			if _, dup := n.Map[kn.Value]; dup {
				return nil, f.err(fmt.Sprintf("duplicate key %q", kn.Value))
			}
			n.Keys = append(n.Keys, kn.Value)
			n.Map[kn.Value] = v
			f.ws()
			if f.i >= len(f.s) {
				return nil, f.err("unterminated { map")
			}
			if f.s[f.i] == ',' {
				f.i++
				f.ws()
				if f.i < len(f.s) && f.s[f.i] == '}' {
					f.i++
					return n, nil
				}
				continue
			}
			if f.s[f.i] == '}' {
				f.i++
				return n, nil
			}
			return nil, f.err(fmt.Sprintf("expected , or } in map, found %q", f.s[f.i:]))
		}
	}
	return f.atom(false)
}

func (f *flow) atom(isKey bool) (*Node, error) {
	f.ws()
	if f.i >= len(f.s) {
		return nil, f.err("unexpected end of flow value")
	}
	c := f.s[f.i]
	if c == '"' || c == '\'' {
		j := f.i + 1
		for j < len(f.s) {
			if f.s[j] == '\\' && c == '"' {
				j += 2
				continue
			}
			if f.s[j] == c {
				if c == '\'' && j+1 < len(f.s) && f.s[j+1] == '\'' {
					j += 2
					continue
				}
				break
			}
			j++
		}
		if j >= len(f.s) {
			return nil, f.err("unterminated quoted string")
		}
		s, err := unquote(f.s[f.i : j+1])
		if err != nil {
			return nil, f.err(err.Error())
		}
		f.i = j + 1
		return &Node{Kind: ScalarNode, Value: s, Quoted: true, Line: f.line}, nil
	}
	j := f.i
	for j < len(f.s) {
		ch := f.s[j]
		if ch == ',' || ch == ']' || ch == '}' || ch == '[' || ch == '{' {
			break
		}
		if ch == ':' && (isKey || j+1 >= len(f.s) || f.s[j+1] == ' ') {
			break
		}
		j++
	}
	v := strings.TrimSpace(f.s[f.i:j])
	f.i = j
	if v == "" {
		return nil, f.err("empty value in flow collection")
	}
	return scalar(v, f.line, f.file)
}
