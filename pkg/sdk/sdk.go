// Package sdk is the public Go API for extending bioaudit.
//
// Most tools need no Go code at all: tool.yaml can use the built-in mock
// data generators and checks. When a tool needs something special, put a
// .go file in its folder that registers it from init():
//
//	package mytool
//
//	import "github.com/medcelerate/bioaudit/pkg/sdk"
//
//	func init() {
//		sdk.RegisterCheck("mytool.no_negative_lengths",
//			"Interval lengths must be >= 0",
//			func(ctx *sdk.CheckContext, args sdk.Args) sdk.CheckResult {
//				out, err := ctx.Output(args.String("output", "merged"))
//				if err != nil {
//					return sdk.Errorf("%v", err)
//				}
//				...
//				return sdk.Passf("all %d intervals have non-negative length", out.Len())
//			})
//	}
//
// then run `make tools` (or `go generate ./tools`) so the binary includes it,
// and use it in tool.yaml as `- type: mytool.no_negative_lengths`.
package sdk

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Status is the outcome of a check, test or run.
type Status string

const (
	Pass  Status = "PASS"
	Warn  Status = "WARN"
	Fail  Status = "FAIL"
	Error Status = "ERROR" // the check itself could not run
	Skip  Status = "SKIP"
	// XFail is a failure that matches a documented known issue.
	XFail Status = "XFAIL"
	// XPass means a documented known issue no longer reproduces (fixed?).
	XPass Status = "XPASS"
)

// Rank orders statuses from best to worst.
func (s Status) Rank() int {
	switch s {
	case Skip:
		return 0
	case Pass:
		return 1
	case XFail:
		return 2
	case Warn, XPass:
		return 3
	case Fail:
		return 4
	case Error:
		return 5
	}
	return 0
}

// Worst returns the worse of two statuses.
func Worst(a, b Status) Status {
	if b.Rank() > a.Rank() {
		return b
	}
	return a
}

// Plot is a chart a check attaches to its result; reports render it as SVG.
type Plot struct {
	Kind      string    `json:"kind"` // scatter | hist | line
	Title     string    `json:"title"`
	XLabel    string    `json:"x_label,omitempty"`
	YLabel    string    `json:"y_label,omitempty"`
	X         []float64 `json:"x,omitempty"`
	Y         []float64 `json:"y,omitempty"`
	Highlight []bool    `json:"highlight,omitempty"` // red points (scatter)
	Labels    []string  `json:"labels,omitempty"`    // x tick labels (line)
	RefLine   string    `json:"ref_line,omitempty"`  // identity | zero | diagonal-neg
	VLine     *float64  `json:"vline,omitempty"`     // hist: reference value
}

// Stat is a named number reported with a check.
type Stat struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// Offender identifies a row that violated a check.
type Offender struct {
	Key    string `json:"key"`
	Detail string `json:"detail"`
}

// CheckResult is what a check returns.
type CheckResult struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	Description string     `json:"description,omitempty"`
	Status      Status     `json:"status"`
	Message     string     `json:"message"`
	Observed    string     `json:"observed,omitempty"`
	Expected    string     `json:"expected,omitempty"`
	Stats       []Stat     `json:"stats,omitempty"`
	Offenders   []Offender `json:"offenders,omitempty"`
	Total       int        `json:"offender_total,omitempty"` // offenders before truncation
	Plots       []Plot     `json:"plots,omitempty"`
	KnownIssue  string     `json:"known_issue,omitempty"`
}

// AddStat appends a named statistic.
func (r *CheckResult) AddStat(name string, v float64) {
	r.Stats = append(r.Stats, Stat{name, v})
}

// AddOffender records an offending row; only the first 50 are kept.
func (r *CheckResult) AddOffender(key, format string, a ...any) {
	r.Total++
	if len(r.Offenders) < 50 {
		r.Offenders = append(r.Offenders, Offender{key, fmt.Sprintf(format, a...)})
	}
}

// Passf, Warnf, Failf, Errorf and Skipf build results.
func Passf(format string, a ...any) CheckResult  { return res(Pass, format, a...) }
func Warnf(format string, a ...any) CheckResult  { return res(Warn, format, a...) }
func Failf(format string, a ...any) CheckResult  { return res(Fail, format, a...) }
func Errorf(format string, a ...any) CheckResult { return res(Error, format, a...) }
func Skipf(format string, a ...any) CheckResult  { return res(Skip, format, a...) }

func res(s Status, format string, a ...any) CheckResult {
	return CheckResult{Status: s, Message: fmt.Sprintf(format, a...)}
}

// CheckContext gives a check everything known about one test execution.
type CheckContext struct {
	Tool    string
	Version string
	Test    string
	WorkDir string

	// Outputs are the parsed tool outputs by name.
	Outputs map[string]*Table
	// Keys gives the row-key column of each output (may be empty).
	Keys map[string]string
	// Truth is the generator's per-row truth (nil for user data), keyed by
	// TruthKey; TruthScalars are dataset-level truths such as n_de.
	Truth        *Table
	TruthKey     string
	TruthScalars map[string]float64
	// TruthTables are extra named truth tables.
	TruthTables map[string]TruthTable
	// Params are the generator parameters.
	Params Args
	// Metrics computed for this execution (tool.yaml `metrics`).
	Metrics map[string]float64

	// Baseline holds the outputs of the same test from another tool
	// version (nil if none), for cross-version comparisons.
	Baseline        map[string]*Table
	BaselineVersion string

	// Related holds outputs of companion runs (e.g. metamorphic variants),
	// by variant name.
	Related map[string]map[string]*Table
}

// Output returns a parsed output by name.
func (c *CheckContext) Output(name string) (*Table, error) {
	if name == "" && len(c.Outputs) == 1 {
		for _, t := range c.Outputs {
			return t, nil
		}
	}
	t, ok := c.Outputs[name]
	if !ok {
		names := make([]string, 0, len(c.Outputs))
		for n := range c.Outputs {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("no output named %q (have: %s)", name, strings.Join(names, ", "))
	}
	return t, nil
}

// WithTruth returns an output joined with the truth table; truth columns are
// prefixed with "truth.". Without truth it returns the output unchanged.
func (c *CheckContext) WithTruth(output string) (*Table, error) {
	t, err := c.Output(output)
	if err != nil {
		return nil, err
	}
	if c.Truth == nil {
		return t, nil
	}
	key := c.Keys[output]
	if key == "" {
		if t.Len() != c.Truth.Len() {
			return nil, fmt.Errorf("output %q has no key column and %d rows vs %d truth rows; set `key:` on the output", output, t.Len(), c.Truth.Len())
		}
		// align by position
		out := NewTable(t.Name, t.Columns...)
		out.Rows = t.Rows
		for _, col := range c.Truth.Columns {
			v, _ := c.Truth.Strings(col)
			out.AddColumn("truth."+col, v)
		}
		return out, nil
	}
	j, _, err := t.Join(key, c.Truth, c.TruthKey, "truth.")
	return j, err
}

// TruthTable returns the named truth table ("" = the main one).
func (c *CheckContext) TruthTable(name string) (*Table, string, error) {
	if name == "none" { // explicitly no truth: checks see the output alone
		return nil, "", nil
	}
	if name == "" {
		return c.Truth, c.TruthKey, nil
	}
	tt, ok := c.TruthTables[name]
	if !ok {
		if c.Truth == nil && len(c.TruthTables) == 0 {
			return nil, "", nil
		}
		names := make([]string, 0, len(c.TruthTables))
		for k := range c.TruthTables {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, "", fmt.Errorf("no truth table %q (have: %s)", name, strings.Join(names, ", "))
	}
	return tt.Table, tt.Key, nil
}

// WithTruthTable joins an output with a named truth table (prefix "truth.").
func (c *CheckContext) WithTruthTable(output, table string) (*Table, error) {
	if table == "" {
		return c.WithTruth(output)
	}
	t, err := c.Output(output)
	if err != nil {
		return nil, err
	}
	tt, key, err := c.TruthTable(table)
	if err != nil || tt == nil {
		return t, err
	}
	okey := c.Keys[output]
	if okey == "" {
		return nil, fmt.Errorf("output %q needs a `key:` to join with truth table %q", output, table)
	}
	j, _, err := t.Join(okey, tt, key, "truth.")
	return j, err
}

// Args are the parameters given to a check, generator or transform in
// tool.yaml. The helpers return a default when a key is absent.
type Args map[string]any

// Has reports whether a key is present.
func (a Args) Has(k string) bool { _, ok := a[k]; return ok }

// String returns a text argument.
func (a Args) String(k, def string) string {
	v, ok := a[k]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// Float returns a numeric argument.
func (a Args) Float(k string, def float64) float64 {
	v, ok := a[k]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case string:
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return f
		}
	}
	return def
}

// Int returns an integer argument.
func (a Args) Int(k string, def int) int { return int(a.Float(k, float64(def))) }

// Bool returns a boolean argument.
func (a Args) Bool(k string, def bool) bool {
	v, ok := a[k]
	if !ok {
		return def
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, err := strconv.ParseBool(x)
		if err == nil {
			return b
		}
	}
	return def
}

// Strings returns a list argument (a single value becomes a one-item list).
func (a Args) Strings(k string) []string {
	v, ok := a[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = Args{"v": e}.String("v", "")
		}
		return out
	case []string:
		return x
	}
	return []string{a.String(k, "")}
}

// Floats returns a numeric list argument.
func (a Args) Floats(k string) []float64 {
	var out []float64
	for _, s := range a.Strings(k) {
		out = append(out, ParseFloat(s))
	}
	return out
}

// Merge returns a copy of a with b's keys added (b wins).
func (a Args) Merge(b Args) Args {
	out := Args{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// CheckFunc implements a check.
type CheckFunc func(ctx *CheckContext, args Args) CheckResult

// ParamDoc documents one parameter of a check, generator or transform.
type ParamDoc struct {
	Name    string
	Default string
	Doc     string
}

// CheckInfo describes a registered check.
type CheckInfo struct {
	Name   string
	Doc    string
	Params []ParamDoc
	Fn     CheckFunc
}

// GenContext is passed to a generator.
type GenContext struct {
	OutDir string // write input files here
	Params Args
	Seed   uint64
}

// GenResult is what a generator produces.
type GenResult struct {
	// Files maps generated input names (e.g. "counts") to file paths.
	Files map[string]string
	// Truth is the per-row ground truth (may be nil) and TruthKey its key.
	Truth    *Table
	TruthKey string
	// Scalars are dataset-level truths (e.g. n_de, total_reads).
	Scalars map[string]float64
	// Tables are extra named truth tables (e.g. "junctions", "reads");
	// checks select one with `truth_table: <name>`.
	Tables map[string]TruthTable
}

// TruthTable is a named truth table with its key column.
type TruthTable struct {
	Table *Table
	Key   string
}

// GeneratorFunc produces a mock dataset.
type GeneratorFunc func(ctx *GenContext) (*GenResult, error)

// GeneratorInfo describes a registered generator.
type GeneratorInfo struct {
	Name    string
	Doc     string
	Outputs []string // names of the files it produces
	Params  []ParamDoc
	Fn      GeneratorFunc
}

// TransformContext is passed to a transform.
type TransformContext struct {
	Files  map[string]string // input name -> path (read these)
	OutDir string            // write transformed files here
	Args   Args
	Seed   uint64
}

// TransformFunc rewrites input files, e.g. to permute rows (metamorphic
// testing) or to corrupt data (negative testing). It returns the new file
// map (unchanged entries may keep their original paths).
type TransformFunc func(ctx *TransformContext) (map[string]string, error)

// TransformInfo describes a registered transform.
type TransformInfo struct {
	Name   string
	Doc    string
	Params []ParamDoc
	Fn     TransformFunc
}

var (
	mu         sync.RWMutex
	checks     = map[string]CheckInfo{}
	generators = map[string]GeneratorInfo{}
	transforms = map[string]TransformInfo{}
)

// RegisterCheck adds a check usable as `type: <name>` in tool.yaml.
// Custom checks should be namespaced, e.g. "mytool.my_check".
func RegisterCheck(name, doc string, fn CheckFunc, params ...ParamDoc) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := checks[name]; dup {
		panic("bioaudit: check registered twice: " + name)
	}
	checks[name] = CheckInfo{name, doc, params, fn}
}

// RegisterGenerator adds a mock-data generator.
func RegisterGenerator(info GeneratorInfo) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := generators[info.Name]; dup {
		panic("bioaudit: generator registered twice: " + info.Name)
	}
	generators[info.Name] = info
}

// RegisterTransform adds an input transform.
func RegisterTransform(info TransformInfo) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := transforms[info.Name]; dup {
		panic("bioaudit: transform registered twice: " + info.Name)
	}
	transforms[info.Name] = info
}

// LookupCheck finds a check by name.
func LookupCheck(name string) (CheckInfo, bool) {
	mu.RLock()
	defer mu.RUnlock()
	c, ok := checks[name]
	return c, ok
}

// LookupGenerator finds a generator by name.
func LookupGenerator(name string) (GeneratorInfo, bool) {
	mu.RLock()
	defer mu.RUnlock()
	g, ok := generators[name]
	return g, ok
}

// LookupTransform finds a transform by name.
func LookupTransform(name string) (TransformInfo, bool) {
	mu.RLock()
	defer mu.RUnlock()
	t, ok := transforms[name]
	return t, ok
}

// Checks lists registered checks sorted by name.
func Checks() []CheckInfo {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]CheckInfo, 0, len(checks))
	for _, c := range checks {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Generators lists registered generators sorted by name.
func Generators() []GeneratorInfo {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]GeneratorInfo, 0, len(generators))
	for _, g := range generators {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Transforms lists registered transforms sorted by name.
func Transforms() []TransformInfo {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]TransformInfo, 0, len(transforms))
	for _, t := range transforms {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// AdapterContext is passed to a native input adapter (a `prepare` step with
// `use:`). It reads Path and writes into Dir, returning the new path.
type AdapterContext struct {
	Input string // input name
	Path  string // current file (or folder)
	Dir   string // empty folder for results
	Args  Args
}

// AdapterFunc prepares an input natively, e.g. indexes a FASTA. It returns
// the path the tool should use from now on.
type AdapterFunc func(ctx *AdapterContext) (string, error)

// AdapterInfo describes a registered adapter.
type AdapterInfo struct {
	Name   string
	Doc    string
	Params []ParamDoc
	Fn     AdapterFunc
}

// FormatFunc parses an output file into a table.
type FormatFunc func(path string, args Args) (*Table, error)

// FormatInfo describes a registered output format.
type FormatInfo struct {
	Name string
	Doc  string
	Fn   FormatFunc
}

var (
	adapters = map[string]AdapterInfo{}
	formats  = map[string]FormatInfo{}
)

// RegisterAdapter adds a native input adapter usable as `prepare: [{use: <name>}]`.
func RegisterAdapter(info AdapterInfo) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := adapters[info.Name]; dup {
		panic("bioaudit: adapter registered twice: " + info.Name)
	}
	adapters[info.Name] = info
}

// LookupAdapter finds an adapter.
func LookupAdapter(name string) (AdapterInfo, bool) {
	mu.RLock()
	defer mu.RUnlock()
	a, ok := adapters[name]
	return a, ok
}

// Adapters lists adapters sorted by name.
func Adapters() []AdapterInfo {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]AdapterInfo, 0, len(adapters))
	for _, a := range adapters {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// RegisterFormat adds an output format usable as `format: <name>`; use it
// for tool-specific file layouts that delimited/text parsing cannot handle.
func RegisterFormat(info FormatInfo) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := formats[info.Name]; dup {
		panic("bioaudit: format registered twice: " + info.Name)
	}
	formats[info.Name] = info
}

// LookupFormat finds a registered output format.
func LookupFormat(name string) (FormatInfo, bool) {
	mu.RLock()
	defer mu.RUnlock()
	f, ok := formats[name]
	return f, ok
}

// Formats lists registered output formats.
func Formats() []FormatInfo {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]FormatInfo, 0, len(formats))
	for _, f := range formats {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
