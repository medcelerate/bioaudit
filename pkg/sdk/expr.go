package sdk

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// Filter evaluates a row filter such as
//
//	padj < 0.05 and abs(truth.true_log2fc) > 0.5
//
// against every row and returns a mask. Supported: comparisons
// (< <= > >= == !=), and/or/not, parentheses, + - * /, abs(), log2(),
// log10(), is_na(), startswith(), endswith(), contains(), len(), numbers
// and quoted strings. Column names may contain
// letters, digits, '_', '.' and '-'... but '-' only inside backticks:
// `my-col`. An empty expression selects every row.
func Filter(t *Table, expr string) ([]bool, error) {
	mask := make([]bool, t.Len())
	if strings.TrimSpace(expr) == "" {
		for i := range mask {
			mask[i] = true
		}
		return mask, nil
	}
	e, err := ParseExpr(expr)
	if err != nil {
		return nil, err
	}
	for _, c := range e.Columns() {
		if !t.Has(c) {
			return nil, fmt.Errorf("filter %q: %w", expr, t.missing(c))
		}
	}
	for i := range t.Rows {
		v := e.eval(t, i)
		mask[i] = v.truthy()
	}
	return mask, nil
}

// Expr is a parsed expression.
type Expr struct {
	root node
	cols []string
}

// Columns lists the column names an expression refers to.
func (e *Expr) Columns() []string { return e.cols }

// Eval evaluates the expression on one row, returning a number (NaN for
// missing) - booleans are 1/0.
func (e *Expr) Eval(t *Table, row int) float64 {
	v := e.root.eval(t, row)
	if v.isStr {
		return ParseFloat(v.s)
	}
	return v.f
}

func (e *Expr) eval(t *Table, row int) val { return e.root.eval(t, row) }

type val struct {
	f     float64
	s     string
	isStr bool
}

func (v val) truthy() bool {
	if v.isStr {
		return v.s != ""
	}
	return !math.IsNaN(v.f) && v.f != 0
}

func (v val) num() float64 {
	if v.isStr {
		return ParseFloat(v.s)
	}
	return v.f
}

func boolVal(b bool) val {
	if b {
		return val{f: 1}
	}
	return val{f: 0}
}

type node interface{ eval(t *Table, row int) val }

type numNode float64
type strNode string
type colNode string
type unary struct {
	op string
	x  node
}
type binary struct {
	op   string
	l, r node
}
type call struct {
	fn   string
	args []node
}

func (n numNode) eval(*Table, int) val { return val{f: float64(n)} }
func (n strNode) eval(*Table, int) val { return val{s: string(n), isStr: true} }
func (n colNode) eval(t *Table, row int) val {
	s := t.Value(row, string(n))
	f := ParseFloat(s)
	if math.IsNaN(f) && !isNAText(s) {
		return val{s: s, isStr: true}
	}
	return val{f: f}
}

func isNAText(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "na", "nan", "null", "none", "n/a", ".":
		return true
	}
	return false
}

func (n unary) eval(t *Table, row int) val {
	x := n.x.eval(t, row)
	switch n.op {
	case "not":
		return boolVal(!x.truthy())
	case "-":
		return val{f: -x.num()}
	}
	return x
}

func (n binary) eval(t *Table, row int) val {
	switch n.op {
	case "and":
		return boolVal(n.l.eval(t, row).truthy() && n.r.eval(t, row).truthy())
	case "or":
		return boolVal(n.l.eval(t, row).truthy() || n.r.eval(t, row).truthy())
	}
	l, r := n.l.eval(t, row), n.r.eval(t, row)
	if (n.op == "==" || n.op == "!=") && (l.isStr || r.isStr) {
		ls, rs := l.s, r.s
		if !l.isStr {
			ls = FormatFloat(l.f)
		}
		if !r.isStr {
			rs = FormatFloat(r.f)
		}
		return boolVal((ls == rs) == (n.op == "=="))
	}
	a, b := l.num(), r.num()
	switch n.op {
	case "+":
		return val{f: a + b}
	case "-":
		return val{f: a - b}
	case "*":
		return val{f: a * b}
	case "/":
		return val{f: a / b}
	}
	if math.IsNaN(a) || math.IsNaN(b) {
		return boolVal(false) // comparisons with NA are false, like SQL
	}
	switch n.op {
	case "<":
		return boolVal(a < b)
	case "<=":
		return boolVal(a <= b)
	case ">":
		return boolVal(a > b)
	case ">=":
		return boolVal(a >= b)
	case "==":
		return boolVal(a == b)
	case "!=":
		return boolVal(a != b)
	}
	return val{f: math.NaN()}
}

func (n call) eval(t *Table, row int) val {
	switch n.fn { // string functions
	case "startswith", "endswith", "contains", "len":
		str := func(v val) string {
			if v.isStr {
				return v.s
			}
			return FormatFloat(v.f)
		}
		x := str(n.args[0].eval(t, row))
		if n.fn == "len" {
			return val{f: float64(len(x))}
		}
		y := str(n.args[1].eval(t, row))
		switch n.fn {
		case "startswith":
			return boolVal(strings.HasPrefix(x, y))
		case "endswith":
			return boolVal(strings.HasSuffix(x, y))
		}
		return boolVal(strings.Contains(x, y))
	}
	var a []float64
	for _, x := range n.args {
		a = append(a, x.eval(t, row).num())
	}
	switch n.fn {
	case "abs":
		return val{f: math.Abs(a[0])}
	case "log2":
		return val{f: math.Log2(a[0])}
	case "log10":
		return val{f: math.Log10(a[0])}
	case "log":
		return val{f: math.Log(a[0])}
	case "sign":
		return val{f: float64(signOf(a[0]))}
	case "is_na":
		v := n.args[0].eval(t, row)
		if v.isStr {
			return boolVal(isNAText(v.s))
		}
		return boolVal(math.IsNaN(v.f))
	case "min":
		return val{f: math.Min(a[0], a[1])}
	case "max":
		return val{f: math.Max(a[0], a[1])}
	case "hasflag": // hasflag(FLAG, 0x2): bitwise test, e.g. on SAM flags
		return boolVal(int64(a[0])&int64(a[1]) != 0)
	}
	return val{f: math.NaN()}
}

func signOf(x float64) int {
	switch {
	case x > 0:
		return 1
	case x < 0:
		return -1
	}
	return 0
}

var funcArity = map[string]int{"abs": 1, "log2": 1, "log10": 1, "log": 1, "sign": 1, "is_na": 1, "min": 2, "max": 2, "hasflag": 2,
	"startswith": 2, "endswith": 2, "contains": 2, "len": 1}

// ParseExpr parses a filter expression.
func ParseExpr(s string) (*Expr, error) {
	toks, err := lex(s)
	if err != nil {
		return nil, err
	}
	p := &exprParser{toks: toks, src: s, seen: map[string]bool{}}
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.i != len(p.toks) {
		return nil, fmt.Errorf("expression %q: unexpected %q", s, p.toks[p.i].v)
	}
	return &Expr{root: n, cols: p.cols}, nil
}

type tok struct {
	kind string // num, str, ident, op, lp, rp, comma
	v    string
}

func lex(s string) ([]tok, error) {
	var out []tok
	for i := 0; i < len(s); {
		c := rune(s[i])
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '(':
			out = append(out, tok{"lp", "("})
			i++
		case c == ')':
			out = append(out, tok{"rp", ")"})
			i++
		case c == ',':
			out = append(out, tok{"comma", ","})
			i++
		case c == '"' || c == '\'':
			j := strings.IndexByte(s[i+1:], byte(c))
			if j < 0 {
				return nil, fmt.Errorf("expression %q: unterminated string", s)
			}
			out = append(out, tok{"str", s[i+1 : i+1+j]})
			i += j + 2
		case c == '`':
			j := strings.IndexByte(s[i+1:], '`')
			if j < 0 {
				return nil, fmt.Errorf("expression %q: unterminated `column`", s)
			}
			out = append(out, tok{"ident", s[i+1 : i+1+j]})
			i += j + 2
		case strings.ContainsRune("<>=!", c):
			if i+1 < len(s) && s[i+1] == '=' {
				out = append(out, tok{"op", s[i : i+2]})
				i += 2
			} else if c == '=' || c == '!' {
				return nil, fmt.Errorf("expression %q: use == or != (found %q)", s, string(c))
			} else {
				out = append(out, tok{"op", string(c)})
				i++
			}
		case strings.ContainsRune("+-*/", c):
			out = append(out, tok{"op", string(c)})
			i++
		case unicode.IsDigit(c) || (c == '.' && i+1 < len(s) && unicode.IsDigit(rune(s[i+1]))):
			j := i
			for j < len(s) && (unicode.IsDigit(rune(s[j])) || s[j] == '.' || s[j] == 'e' || s[j] == 'E' ||
				((s[j] == '-' || s[j] == '+') && j > i && (s[j-1] == 'e' || s[j-1] == 'E'))) {
				j++
			}
			out = append(out, tok{"num", s[i:j]})
			i = j
		case unicode.IsLetter(c) || c == '_':
			j := i
			for j < len(s) && (unicode.IsLetter(rune(s[j])) || unicode.IsDigit(rune(s[j])) || s[j] == '_' || s[j] == '.') {
				j++
			}
			out = append(out, tok{"ident", s[i:j]})
			i = j
		default:
			return nil, fmt.Errorf("expression %q: unexpected character %q", s, string(c))
		}
	}
	return out, nil
}

type exprParser struct {
	toks []tok
	i    int
	src  string
	cols []string
	seen map[string]bool
}

func (p *exprParser) peek() *tok {
	if p.i < len(p.toks) {
		return &p.toks[p.i]
	}
	return nil
}

func (p *exprParser) isWord(w string) bool {
	t := p.peek()
	return t != nil && t.kind == "ident" && strings.EqualFold(t.v, w)
}

func (p *exprParser) or() (node, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.isWord("or") {
		p.i++
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		l = binary{"or", l, r}
	}
	return l, nil
}

func (p *exprParser) and() (node, error) {
	l, err := p.not()
	if err != nil {
		return nil, err
	}
	for p.isWord("and") {
		p.i++
		r, err := p.not()
		if err != nil {
			return nil, err
		}
		l = binary{"and", l, r}
	}
	return l, nil
}

func (p *exprParser) not() (node, error) {
	if p.isWord("not") {
		p.i++
		x, err := p.not()
		if err != nil {
			return nil, err
		}
		return unary{"not", x}, nil
	}
	return p.cmp()
}

func (p *exprParser) cmp() (node, error) {
	l, err := p.add()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t != nil && t.kind == "op" && strings.ContainsAny(t.v, "<>=!") {
		p.i++
		r, err := p.add()
		if err != nil {
			return nil, err
		}
		return binary{t.v, l, r}, nil
	}
	return l, nil
}

func (p *exprParser) add() (node, error) {
	l, err := p.mul()
	if err != nil {
		return nil, err
	}
	for t := p.peek(); t != nil && t.kind == "op" && (t.v == "+" || t.v == "-"); t = p.peek() {
		p.i++
		r, err := p.mul()
		if err != nil {
			return nil, err
		}
		l = binary{t.v, l, r}
	}
	return l, nil
}

func (p *exprParser) mul() (node, error) {
	l, err := p.unary()
	if err != nil {
		return nil, err
	}
	for t := p.peek(); t != nil && t.kind == "op" && (t.v == "*" || t.v == "/"); t = p.peek() {
		p.i++
		r, err := p.unary()
		if err != nil {
			return nil, err
		}
		l = binary{t.v, l, r}
	}
	return l, nil
}

func (p *exprParser) unary() (node, error) {
	if t := p.peek(); t != nil && t.kind == "op" && t.v == "-" {
		p.i++
		x, err := p.unary()
		if err != nil {
			return nil, err
		}
		return unary{"-", x}, nil
	}
	return p.primary()
}

func (p *exprParser) primary() (node, error) {
	t := p.peek()
	if t == nil {
		return nil, fmt.Errorf("expression %q: unexpected end", p.src)
	}
	p.i++
	switch t.kind {
	case "num":
		f, err := strconv.ParseFloat(t.v, 64)
		if err != nil {
			return nil, fmt.Errorf("expression %q: bad number %q", p.src, t.v)
		}
		return numNode(f), nil
	case "str":
		return strNode(t.v), nil
	case "lp":
		n, err := p.or()
		if err != nil {
			return nil, err
		}
		if nt := p.peek(); nt == nil || nt.kind != "rp" {
			return nil, fmt.Errorf("expression %q: missing )", p.src)
		}
		p.i++
		return n, nil
	case "ident":
		if nt := p.peek(); nt != nil && nt.kind == "lp" {
			fn := strings.ToLower(t.v)
			ar, ok := funcArity[fn]
			if !ok {
				return nil, fmt.Errorf("expression %q: unknown function %s()", p.src, t.v)
			}
			p.i++
			var args []node
			for {
				a, err := p.or()
				if err != nil {
					return nil, err
				}
				args = append(args, a)
				nt := p.peek()
				if nt == nil {
					return nil, fmt.Errorf("expression %q: missing )", p.src)
				}
				p.i++
				if nt.kind == "rp" {
					break
				}
				if nt.kind != "comma" {
					return nil, fmt.Errorf("expression %q: expected , or )", p.src)
				}
			}
			if len(args) != ar {
				return nil, fmt.Errorf("expression %q: %s() takes %d argument(s)", p.src, fn, ar)
			}
			return call{fn, args}, nil
		}
		switch strings.ToLower(t.v) {
		case "true":
			return numNode(1), nil
		case "false":
			return numNode(0), nil
		case "na", "nan":
			return numNode(math.NaN()), nil
		}
		if !p.seen[t.v] {
			p.seen[t.v] = true
			p.cols = append(p.cols, t.v)
		}
		return colNode(t.v), nil
	}
	return nil, fmt.Errorf("expression %q: unexpected %q", p.src, t.v)
}
