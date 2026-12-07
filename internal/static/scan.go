package static

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Language detection by file extension.
var extLang = map[string]string{
	".py": "python", ".pyx": "python", ".smk": "python",
	".r": "r", ".R": "r",
	".c": "c", ".h": "c",
	".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp", ".hpp": "cpp", ".hh": "cpp", ".hxx": "cpp",
	".go": "go", ".java": "java", ".rs": "rust", ".js": "javascript", ".ts": "javascript",
	".jl": "julia", ".pl": "perl", ".pm": "perl", ".sh": "shell", ".bash": "shell",
	".nf": "groovy", ".groovy": "groovy", ".wdl": "wdl",
}

// LanguageOf returns the language for a file path ("" if unknown).
func LanguageOf(path string) string {
	base := filepath.Base(path)
	if base == "Snakefile" {
		return "python"
	}
	ext := filepath.Ext(path)
	if l, ok := extLang[ext]; ok {
		return l
	}
	return extLang[strings.ToLower(ext)]
}

type syntax struct {
	line        []string // line comment markers
	blockOpen   string
	blockClose  string
	triple      bool // python triple-quoted strings
	rawBacktick bool // Go raw strings
	singleQuote bool // ' delimits strings (not chars-as-strings like C, but fine)
}

func syntaxOf(lang string) syntax {
	switch lang {
	case "python":
		return syntax{line: []string{"#"}, triple: true, singleQuote: true}
	case "r", "shell", "perl", "julia":
		return syntax{line: []string{"#"}, singleQuote: true}
	case "go":
		return syntax{line: []string{"//"}, blockOpen: "/*", blockClose: "*/", rawBacktick: true, singleQuote: true}
	default: // c, cpp, java, rust, javascript, groovy, wdl
		return syntax{line: []string{"//"}, blockOpen: "/*", blockClose: "*/", singleQuote: true}
	}
}

// prepared holds per-line views of a source file.
type prepared struct {
	raw    []string // original lines
	code   []string // comments removed (strings kept, python docstrings blanked)
	masked []string // comments removed and string contents blanked (for structure)
}

// prepare strips comments and masks strings with a small state machine.
// Output lines keep their original length/columns so line numbers match.
func prepare(src, lang string) *prepared {
	sx := syntaxOf(lang)
	b := []byte(src)
	code := make([]byte, len(b))
	mask := make([]byte, len(b))
	copy(code, b)
	copy(mask, b)
	blank := func(buf []byte, i, j int) {
		for k := i; k < j && k < len(buf); k++ {
			if buf[k] != '\n' {
				buf[k] = ' '
			}
		}
	}
	for i := 0; i < len(b); {
		c := b[i]
		// line comment
		lc := false
		for _, m := range sx.line {
			if strings.HasPrefix(string(b[i:min(len(b), i+len(m))]), m) {
				lc = true
			}
		}
		if lc {
			j := i
			for j < len(b) && b[j] != '\n' {
				j++
			}
			blank(code, i, j)
			blank(mask, i, j)
			i = j
			continue
		}
		if sx.blockOpen != "" && strings.HasPrefix(string(b[i:min(len(b), i+2)]), sx.blockOpen) {
			j := strings.Index(string(b[i+2:]), sx.blockClose)
			end := len(b)
			if j >= 0 {
				end = i + 2 + j + len(sx.blockClose)
			}
			blank(code, i, end)
			blank(mask, i, end)
			i = end
			continue
		}
		if sx.triple && (strings.HasPrefix(string(b[i:min(len(b), i+3)]), `"""`) || strings.HasPrefix(string(b[i:min(len(b), i+3)]), `'''`)) {
			q := string(b[i : i+3])
			j := strings.Index(string(b[i+3:]), q)
			end := len(b)
			if j >= 0 {
				end = i + 3 + j + 3
			}
			blank(code, i+3, end-3) // docstrings/long strings: drop text
			blank(mask, i+3, end-3)
			i = end
			continue
		}
		if c == '"' || (c == '\'' && sx.singleQuote) || (c == '`' && sx.rawBacktick) {
			j := i + 1
			for j < len(b) && b[j] != c {
				if b[j] == '\\' && c != '`' {
					j++
				} else if b[j] == '\n' && c != '`' {
					break // unterminated on this line (e.g. apostrophe in R/shell text)
				}
				j++
			}
			blank(mask, i+1, min(j, len(b)))
			i = j + 1
			continue
		}
		i++
	}
	return &prepared{
		raw:    strings.Split(src, "\n"),
		code:   strings.Split(string(code), "\n"),
		masked: strings.Split(string(mask), "\n"),
	}
}

// function is a function/method body region (1-based inclusive lines).
type function struct {
	name       string
	start, end int
}

var (
	pyDef     = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_]\w*)`)
	rFunc     = regexp.MustCompile(`([A-Za-z_.][\w.]*)\s*(?:<-|<<-|=)\s*function\s*\(`)
	rMethod   = regexp.MustCompile(`set(?:Method|Generic|Replace)\(\s*["']([\w.<-]+)["']`)
	rAnon     = regexp.MustCompile(`function\s*\(`)
	cHeadTail = regexp.MustCompile(`\)\s*(?:const\s*)?(?:noexcept\s*)?(?:override\s*)?(?:->\s*[\w:<>,\s\*&]+)?(?:\([^)]*\)\s*)?(?:[\w:<>,\s\*&\[\]]*)?$`)
	cName     = regexp.MustCompile(`([A-Za-z_~][\w:~]*)\s*(?:<[^()]*>)?\s*\($`)
	cKeyword  = map[string]bool{"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true, "sizeof": true, "else": true, "do": true, "foreach": true, "elif": true}
)

// functions extracts function regions.
func functions(p *prepared, lang string) []function {
	switch lang {
	case "python":
		return pyFunctions(p)
	case "r":
		return braceFunctions(p, rFunctionStarts(p))
	case "shell", "perl", "julia", "wdl":
		return nil
	default:
		return braceFunctions(p, cFunctionStarts(p))
	}
}

func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }

func pyFunctions(p *prepared) []function {
	var out []function
	lines := p.masked
	for i, l := range lines {
		m := pyDef.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		ind := len(m[1])
		// header may span lines until a line ending with ':' at paren depth 0
		depth, j := 0, i
		for ; j < len(lines); j++ {
			for _, ch := range lines[j] {
				switch ch {
				case '(', '[', '{':
					depth++
				case ')', ']', '}':
					depth--
				}
			}
			if depth <= 0 && strings.HasSuffix(strings.TrimRight(lines[j], " \t"), ":") {
				break
			}
		}
		end := j
		for k := j + 1; k < len(lines); k++ {
			if strings.TrimSpace(lines[k]) == "" {
				continue
			}
			if indentOf(lines[k]) <= ind {
				break
			}
			end = k
		}
		out = append(out, function{name: m[2], start: i + 1, end: end + 1})
	}
	return out
}

type fstart struct {
	name  string
	line  int  // 0-based line of the header
	col   int  // column to search for the opening brace from
	paren bool // col is just inside "function(": skip the argument list first (R)
}

func rFunctionStarts(p *prepared) []fstart {
	var out []fstart
	for i, l := range p.masked {
		raw := p.code[i]
		if locs := rFunc.FindAllStringSubmatchIndex(l, -1); locs != nil {
			for _, loc := range locs {
				out = append(out, fstart{name: l[loc[2]:loc[3]], line: i, col: loc[1], paren: true})
			}
			continue
		}
		if loc := rAnon.FindStringIndex(l); loc != nil {
			name := "<anonymous>"
			if m := rMethod.FindStringSubmatch(raw); m != nil {
				name = m[1]
			}
			out = append(out, fstart{name: name, line: i, col: loc[1], paren: true})
		}
	}
	return out
}

func cFunctionStarts(p *prepared) []fstart {
	var out []fstart
	// Find each '{' and inspect the text before it (back to ; { } or a
	// preprocessor line) to decide whether it opens a function body.
	joined := strings.Join(p.masked, "\n")
	lineAt := lineIndex(joined)
	for i := 0; i < len(joined); i++ {
		if joined[i] != '{' {
			continue
		}
		j := i - 1
		for j >= 0 && joined[j] != ';' && joined[j] != '{' && joined[j] != '}' {
			j--
		}
		head := strings.TrimSpace(joined[j+1 : i])
		// drop preprocessor lines
		var keep []string
		for _, hl := range strings.Split(head, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(hl), "#") {
				keep = append(keep, hl)
			}
		}
		head = strings.Join(keep, " ")
		if !strings.Contains(head, "(") || strings.Contains(head, "=") && !strings.Contains(head, "operator") {
			continue
		}
		if !cHeadTail.MatchString(head) {
			continue
		}
		open := strings.Index(head, "(")
		// Go methods: func (r *T) Name(...)
		h := head
		if k := strings.LastIndex(h, "func "); k >= 0 && (k == 0 || h[k-1] == ' ' || h[k-1] == '\n') {
			h = h[k:]
			h = strings.TrimPrefix(h, "func ")
			if strings.HasPrefix(h, "(") {
				if k := strings.Index(h, ")"); k >= 0 {
					h = strings.TrimSpace(h[k+1:])
				}
			}
			open = strings.Index(h, "(")
		}
		if open <= 0 {
			continue
		}
		m := cName.FindStringSubmatch(strings.TrimSpace(h[:open+1]))
		if m == nil || cKeyword[m[1]] {
			continue
		}
		out = append(out, fstart{name: m[1], line: lineAt(i), col: i - lineStart(joined, i)})
	}
	return out
}

func lineIndex(s string) func(int) int {
	var starts []int
	starts = append(starts, 0)
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return func(off int) int {
		lo, hi := 0, len(starts)-1
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if starts[mid] <= off {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		return lo
	}
}

func lineStart(s string, off int) int {
	k := strings.LastIndexByte(s[:off], '\n')
	return k + 1
}

// braceFunctions finds the body of each start by brace matching on masked
// text. Bodies without braces (R one-liners) end at the header line.
func braceFunctions(p *prepared, starts []fstart) []function {
	var out []function
	for _, s := range starts {
		if s.paren {
			// R: skip the (possibly multi-line) argument list, then the body
			// is a { block } or a single expression on the closing line.
			li, ci, depth := s.line, s.col, 1
			for depth > 0 && li < len(p.masked) {
				for ; ci < len(p.masked[li]) && depth > 0; ci++ {
					switch p.masked[li][ci] {
					case '(':
						depth++
					case ')':
						depth--
					}
				}
				if depth > 0 {
					li, ci = li+1, 0
				}
			}
			// next non-space character
			nl, nc := li, ci
			for nl < len(p.masked) {
				rest := strings.TrimLeft(p.masked[nl][min(nc, len(p.masked[nl])):], " \t")
				if rest != "" {
					if rest[0] != '{' {
						nl = -1
					} else {
						nc = len(p.masked[nl]) - len(rest)
					}
					break
				}
				nl, nc = nl+1, 0
			}
			if nl < 0 || nl >= len(p.masked) {
				out = append(out, function{name: s.name, start: s.line + 1, end: min(li, len(p.masked)-1) + 1})
				continue
			}
			body := braceFunctions(p, []fstart{{name: s.name, line: nl, col: nc}})
			if len(body) == 1 {
				out = append(out, function{name: s.name, start: s.line + 1, end: body[0].end})
			}
			continue
		}
		depth := 0
		opened := false
		end := s.line
	scan:
		for li := s.line; li < len(p.masked); li++ {
			l := p.masked[li]
			from := 0
			if li == s.line {
				from = min(s.col, len(l))
			}
			for ci := from; ci < len(l); ci++ {
				switch l[ci] {
				case '{':
					depth++
					opened = true
				case '}':
					depth--
					if opened && depth == 0 {
						end = li
						break scan
					}
				}
			}
			if !opened && li > s.line+3 {
				break // no body brace soon after header: one-liner
			}
			end = li
		}
		if !opened {
			end = s.line
		}
		out = append(out, function{name: s.name, start: s.line + 1, end: end + 1})
	}
	return out
}
