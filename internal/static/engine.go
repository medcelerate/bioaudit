// Package static is bioaudit's static bug hunter. It scans tool source code
// with a pack of bioinformatics-aware rules (data-provenance mismatches,
// numeric and statistical pitfalls, coordinate conventions, silent error
// handling) and can import findings from external analyzers via SARIF.
//
// Rules are regular expressions with structure: they can be scoped to a
// line, a function body or a whole file, and combine "must contain" and
// "must not contain" conditions. That is enough to express bugs like the
// DESeq2/PyDESeq2 lfcShrink mismatch: "a function that refits the model on
// raw counts, in a file that elsewhere uses outlier-replaced counts".
package static

import (
	"crypto/sha1"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/medcelerate/bioaudit/internal/yamlx"
)

//go:embed rules/*.yaml
var builtinRules embed.FS

// Severities from most to least serious.
var severityRank = map[string]int{"critical": 5, "high": 4, "medium": 3, "low": 2, "info": 1, "none": 0}

// SeverityRank orders severities (unknown = 0).
func SeverityRank(s string) int { return severityRank[s] }

// Rule is one static check.
type Rule struct {
	ID         string   `yaml:"id"`
	Title      string   `yaml:"title"`
	Severity   string   `yaml:"severity"`
	Languages  []string `yaml:"languages"`
	Scope      string   `yaml:"scope"`   // line (default) | function | file
	Pattern    string   `yaml:"pattern"` // line that triggers (line scope) / location anchor
	Unless     string   `yaml:"unless"`  // line scope: same line must not match
	FileHas    []string `yaml:"file_has"`
	FileLacks  []string `yaml:"file_lacks"`
	FuncHas    []string `yaml:"function_has"`
	FuncLacks  []string `yaml:"function_lacks"`
	FuncNamed  string   `yaml:"function_named"`
	Message    string   `yaml:"message"`
	Rationale  string   `yaml:"rationale"`
	Fix        string   `yaml:"fix"`
	References []string `yaml:"references"`
	Tags       []string `yaml:"tags"`
	Pack       string   `yaml:"-"`

	pattern, unless, funcNamed      *regexp.Regexp
	fileHas, fileLacks, fhas, flack []*regexp.Regexp
}

type rulePack struct {
	Rules []Rule `yaml:"rules"`
}

func (r *Rule) compile() error {
	c := func(s string) (*regexp.Regexp, error) {
		if s == "" {
			return nil, nil
		}
		re, err := regexp.Compile(s)
		if err != nil {
			return nil, fmt.Errorf("rule %s: bad regex %q: %v", r.ID, s, err)
		}
		return re, nil
	}
	cs := func(ss []string) ([]*regexp.Regexp, error) {
		var out []*regexp.Regexp
		for _, s := range ss {
			re, err := c(s)
			if err != nil {
				return nil, err
			}
			out = append(out, re)
		}
		return out, nil
	}
	var err error
	if r.pattern, err = c(r.Pattern); err != nil {
		return err
	}
	if r.unless, err = c(r.Unless); err != nil {
		return err
	}
	if r.funcNamed, err = c(r.FuncNamed); err != nil {
		return err
	}
	if r.fileHas, err = cs(r.FileHas); err != nil {
		return err
	}
	if r.fileLacks, err = cs(r.FileLacks); err != nil {
		return err
	}
	if r.fhas, err = cs(r.FuncHas); err != nil {
		return err
	}
	if r.flack, err = cs(r.FuncLacks); err != nil {
		return err
	}
	if r.Scope == "" {
		r.Scope = "line"
	}
	switch r.Scope {
	case "line":
		if r.pattern == nil {
			return fmt.Errorf("rule %s: line scope needs `pattern`", r.ID)
		}
	case "function":
		if len(r.fhas) == 0 && r.pattern == nil {
			return fmt.Errorf("rule %s: function scope needs `function_has` or `pattern`", r.ID)
		}
	case "file":
		if len(r.fileHas) == 0 && r.pattern == nil {
			return fmt.Errorf("rule %s: file scope needs `file_has` or `pattern`", r.ID)
		}
	default:
		return fmt.Errorf("rule %s: scope must be line, function or file", r.ID)
	}
	if _, ok := severityRank[r.Severity]; !ok || r.Severity == "none" {
		return fmt.Errorf("rule %s: severity must be critical, high, medium, low or info", r.ID)
	}
	if r.ID == "" || r.Title == "" {
		return fmt.Errorf("rule in %s: needs id and title", r.Pack)
	}
	return nil
}

func (r *Rule) appliesTo(lang string) bool {
	if len(r.Languages) == 0 {
		return true
	}
	for _, l := range r.Languages {
		if l == lang || (l == "c-family" && (lang == "c" || lang == "cpp")) {
			return true
		}
	}
	return false
}

// LoadRules loads the built-in rule pack plus any extra rule folders.
func LoadRules(extraDirs ...string) ([]*Rule, error) {
	var rules []*Rule
	seen := map[string]string{}
	add := func(pack string, data []byte) error {
		var p rulePack
		if err := yamlx.Unmarshal(pack, data, &p); err != nil {
			return err
		}
		for i := range p.Rules {
			r := p.Rules[i]
			r.Pack = pack
			if err := r.compile(); err != nil {
				return fmt.Errorf("%s: %w", pack, err)
			}
			if prev, dup := seen[r.ID]; dup {
				return fmt.Errorf("rule %s defined in both %s and %s", r.ID, prev, pack)
			}
			seen[r.ID] = pack
			rules = append(rules, &r)
		}
		return nil
	}
	err := fs.WalkDir(builtinRules, "rules", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := builtinRules.ReadFile(path)
		if err != nil {
			return err
		}
		return add("builtin:"+filepath.Base(path), data)
	})
	if err != nil {
		return nil, err
	}
	for _, dir := range extraDirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			if err := add(f, data); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].ID < rules[j].ID })
	return rules, nil
}

// Finding is one reported issue.
type Finding struct {
	RuleID      string   `json:"rule_id"`
	Title       string   `json:"title"`
	Severity    string   `json:"severity"`
	File        string   `json:"file"`
	Line        int      `json:"line"`
	Function    string   `json:"function,omitempty"`
	Snippet     string   `json:"snippet"`
	Message     string   `json:"message"`
	Rationale   string   `json:"rationale,omitempty"`
	Fix         string   `json:"fix,omitempty"`
	References  []string `json:"references,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Fingerprint string   `json:"fingerprint"`
	Analyzer    string   `json:"analyzer"`
}

// Options controls Analyze.
type Options struct {
	Include   []string // glob patterns (relative to root); default: everything
	Exclude   []string // glob patterns
	Languages []string // restrict to these languages
	Disable   []string // rule IDs to skip
}

// DefaultExclude skips vendored code, tests and docs, which produce noise.
var DefaultExclude = []string{".git/**", "**/node_modules/**", "**/vendor/**", "**/tests/**", "**/test/**",
	"**/testthat/**", "**/docs/**", "**/doc/**", "**/examples/**", "**/third_party/**", "**/htslib/**"}

// Result is the output of Analyze.
type Result struct {
	Root          string         `json:"root"`
	FilesScanned  int            `json:"files_scanned"`
	LinesScanned  int            `json:"lines_scanned"`
	RulesApplied  int            `json:"rules_applied"`
	Findings      []Finding      `json:"findings"`
	BySeverity    map[string]int `json:"by_severity"`
	Languages     map[string]int `json:"languages"`
	Notes         []string       `json:"notes,omitempty"`
	SuppressedCnt int            `json:"suppressed"`
}

// Analyze scans all matching source files under root.
func Analyze(root string, rules []*Rule, opt Options) (*Result, error) {
	res := &Result{Root: root, BySeverity: map[string]int{}, Languages: map[string]int{}}
	disabled := map[string]bool{}
	for _, id := range opt.Disable {
		disabled[id] = true
	}
	var active []*Rule
	for _, r := range rules {
		if !disabled[r.ID] {
			active = append(active, r)
		}
	}
	res.RulesApplied = len(active)
	langOK := func(l string) bool {
		if len(opt.Languages) == 0 {
			return true
		}
		for _, x := range opt.Languages {
			if x == l {
				return true
			}
		}
		return false
	}
	exclude := append(append([]string(nil), DefaultExclude...), opt.Exclude...)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && matchAny(exclude, rel+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		lang := LanguageOf(path)
		if lang == "" || !langOK(lang) {
			return nil
		}
		if matchAny(exclude, rel) || (len(opt.Include) > 0 && !matchAny(opt.Include, rel)) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 5<<20 {
			return nil // skip huge/generated files
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		res.FilesScanned++
		res.Languages[lang]++
		fs, sup, nlines := analyzeFile(rel, string(data), lang, active)
		res.LinesScanned += nlines
		res.SuppressedCnt += sup
		res.Findings = append(res.Findings, fs...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(res.Findings, func(i, j int) bool {
		a, b := res.Findings[i], res.Findings[j]
		if severityRank[a.Severity] != severityRank[b.Severity] {
			return severityRank[a.Severity] > severityRank[b.Severity]
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	for _, f := range res.Findings {
		res.BySeverity[f.Severity]++
	}
	return res, nil
}

var ignoreRe = regexp.MustCompile(`bioaudit:ignore(?:\[([A-Za-z0-9_,\- ]+)\])?`)

func suppressed(p *prepared, line int, id string) bool {
	for k, l := range []int{line - 1, line - 2} { // 0-based current and previous line
		if l < 0 || l >= len(p.raw) {
			continue
		}
		// a marker on the previous line only counts on a comment-only line
		if k == 1 && strings.TrimSpace(p.code[l]) != "" {
			continue
		}
		m := ignoreRe.FindStringSubmatch(p.raw[l])
		if m == nil {
			continue
		}
		if m[1] == "" {
			return true
		}
		for _, x := range strings.Split(m[1], ",") {
			if strings.TrimSpace(x) == id {
				return true
			}
		}
	}
	return false
}

// analyzeFile applies rules to one file.
func analyzeFile(rel, src, lang string, rules []*Rule) ([]Finding, int, int) {
	p := prepare(src, lang)
	var funcs []function
	funcsDone := false
	codeText := strings.Join(p.code, "\n")
	var out []Finding
	sup := 0
	seen := map[string]bool{}
	emit := func(r *Rule, line int, fn string) {
		if line < 1 || line > len(p.raw) {
			return
		}
		key := fmt.Sprintf("%s:%d", r.ID, line)
		if seen[key] {
			return
		}
		seen[key] = true
		if suppressed(p, line, r.ID) {
			sup++
			return
		}
		snippet := strings.TrimSpace(p.raw[line-1])
		if len(snippet) > 200 {
			snippet = snippet[:200] + "…"
		}
		msg := r.Message
		if msg == "" {
			msg = r.Title
		}
		out = append(out, Finding{
			RuleID: r.ID, Title: r.Title, Severity: r.Severity, File: rel, Line: line, Function: fn,
			Snippet: snippet, Message: msg, Rationale: r.Rationale, Fix: r.Fix, References: r.References, Tags: r.Tags,
			Fingerprint: fingerprint(r.ID, rel, fn, snippet), Analyzer: "bioaudit",
		})
	}
	for _, r := range rules {
		if !r.appliesTo(lang) {
			continue
		}
		// file-level gates
		ok := true
		for _, re := range r.fileHas {
			if !re.MatchString(codeText) {
				ok = false
				break
			}
		}
		for _, re := range r.fileLacks {
			if ok && re.MatchString(codeText) {
				ok = false
			}
		}
		if !ok {
			continue
		}
		switch r.Scope {
		case "line":
			for i, l := range p.code {
				if r.unless != nil && r.unless.MatchString(l) {
					continue
				}
				for _, loc := range r.pattern.FindAllStringIndex(l, -1) {
					if !inString(p, i, loc[0]) {
						emit(r, i+1, "")
						break
					}
				}
			}
		case "file":
			anchor := r.pattern
			if anchor == nil {
				anchor = r.fileHas[0]
			}
			for i, l := range p.code {
				if anchor.MatchString(l) {
					emit(r, i+1, "")
					break
				}
			}
		case "function":
			if !funcsDone {
				funcs = functions(p, lang)
				funcsDone = true
			}
			// innermost function wins: process by size ascending and skip
			// trigger lines already reported for this rule
			fs := append([]function(nil), funcs...)
			sort.Slice(fs, func(i, j int) bool { return fs[i].end-fs[i].start < fs[j].end-fs[j].start })
			for _, fn := range fs {
				if r.funcNamed != nil && !r.funcNamed.MatchString(fn.name) {
					continue
				}
				body := strings.Join(p.code[fn.start-1:min(fn.end, len(p.code))], "\n")
				match := true
				for _, re := range r.fhas {
					if !re.MatchString(body) {
						match = false
						break
					}
				}
				for _, re := range r.flack {
					if match && re.MatchString(body) {
						match = false
					}
				}
				if !match {
					continue
				}
				anchor := r.pattern
				if anchor == nil {
					anchor = r.fhas[0]
				}
				for li := fn.start; li <= fn.end && li <= len(p.code); li++ {
					if anchor.MatchString(p.code[li-1]) {
						emit(r, li, fn.name)
						break
					}
				}
			}
		}
	}
	return out, sup, len(p.raw)
}

// inString reports whether column col of line i lies inside a string
// literal (masked to blanks in the structural view).
func inString(p *prepared, i, col int) bool {
	if i >= len(p.masked) || col >= len(p.masked[i]) || col >= len(p.code[i]) {
		return false
	}
	return p.masked[i][col] == ' ' && p.code[i][col] != ' '
}

func fingerprint(parts ...string) string {
	h := sha1.New()
	for _, p := range parts {
		h.Write([]byte(strings.Join(strings.Fields(p), " ")))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// matchAny reports whether rel matches any glob (supports **).
func matchAny(globs []string, rel string) bool {
	for _, g := range globs {
		if globMatch(g, rel) {
			return true
		}
	}
	return false
}

var globCache = map[string]*regexp.Regexp{}

func globMatch(glob, path string) bool {
	re, ok := globCache[glob]
	if !ok {
		var b strings.Builder
		b.WriteString("^")
		for i := 0; i < len(glob); i++ {
			c := glob[i]
			switch {
			case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
				i++
				if i+1 < len(glob) && glob[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			case c == '*':
				b.WriteString("[^/]*")
			case c == '?':
				b.WriteString("[^/]")
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		b.WriteString("$")
		re = regexp.MustCompile(b.String())
		globCache[glob] = re
	}
	if re.MatchString(path) {
		return true
	}
	// "dir/**" should also match "dir/" itself
	return strings.HasSuffix(path, "/") && re.MatchString(strings.TrimSuffix(path, "/")+"/x")
}
