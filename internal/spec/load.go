package spec

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/template"
	"time"

	"github.com/medcelerate/bioaudit/internal/yamlx"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// FileName is the spec file inside each tool folder.
const FileName = "tool.yaml"

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// Load reads and normalizes tools/<dir>/tool.yaml.
func Load(dir string) (*Tool, error) {
	file := filepath.Join(dir, FileName)
	var t Tool
	if err := yamlx.UnmarshalFile(file, &t); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	t.Dir, t.File = abs, file
	if t.Name == "" {
		t.Name = filepath.Base(abs)
	}
	t.applyDefaults()
	return &t, nil
}

func (t *Tool) applyDefaults() {
	if t.Title == "" {
		t.Title = t.Name
	}
	if t.Timeout == 0 {
		t.Timeout = 10 * time.Minute
	}
	if t.Environment.Kind == "" {
		switch {
		case t.Environment.Image != "":
			t.Environment.Kind = "docker"
		case len(t.Environment.Packages) > 0:
			t.Environment.Kind = "conda"
		case len(t.Environment.Setup) > 0:
			t.Environment.Kind = "setup"
		default:
			t.Environment.Kind = "host"
		}
	}
	if t.Versions.Default == "" && len(t.Versions.Matrix) > 0 {
		t.Versions.Default = t.Versions.Matrix[len(t.Versions.Matrix)-1]
	}
	if t.UserData.Dir == "" {
		t.UserData.Dir = "userdata"
	}
	for i := range t.Outputs {
		o := &t.Outputs[i]
		if o.Format == "" {
			switch {
			case len(o.Extract) > 0:
				o.Format = "text"
			case strings.HasSuffix(o.File, ".csv"):
				o.Format = "csv"
			case strings.HasSuffix(o.File, ".bed"):
				o.Format = "bed"
			case strings.HasSuffix(o.File, ".vcf"):
				o.Format = "vcf"
			case strings.HasSuffix(o.File, ".json"):
				o.Format = "json"
			default:
				o.Format = "tsv"
			}
		}
		if o.File == "" && !o.Stdout {
			o.File = o.Name + "." + map[string]string{"text": "txt"}[o.Format]
			if strings.HasSuffix(o.File, ".") {
				o.File += o.Format
			}
		}
	}
	for i := range t.Tests {
		if t.Tests[i].Expect.Exit == "" {
			t.Tests[i].Expect.Exit = "zero"
		}
	}
}

// LoadAll loads every tool folder under root (folders starting with "_" or
// "." are skipped). Errors are collected, not fatal.
func LoadAll(root string) ([]*Tool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var tools []*Tool
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "_") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
			continue
		}
		t, err := Load(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		tools = append(tools, t)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools, errors.Join(errs...)
}

// Find loads one tool by name from root.
func Find(root, name string) (*Tool, error) {
	dir := filepath.Join(root, name)
	if _, err := os.Stat(filepath.Join(dir, FileName)); err == nil {
		return Load(dir)
	}
	tools, _ := LoadAll(root)
	var names []string
	for _, t := range tools {
		if t.Name == name {
			return t, nil
		}
		names = append(names, t.Name)
	}
	return nil, fmt.Errorf("no tool %q in %s (available: %s)", name, root, strings.Join(names, ", "))
}

// Output returns an output by name.
func (t *Tool) Output(name string) (*Output, bool) {
	for i := range t.Outputs {
		if t.Outputs[i].Name == name {
			return &t.Outputs[i], true
		}
	}
	return nil, false
}

// SelectVersions resolves which versions to run.
func (t *Tool) SelectVersions(requested []string, all bool) []string {
	switch {
	case len(requested) > 0:
		return requested
	case all && len(t.Versions.Matrix) > 0:
		return t.Versions.Matrix
	case t.Versions.Default != "":
		return []string{t.Versions.Default}
	}
	return []string{""} // host tool: version detected at run time
}

// Validate checks a tool spec for mistakes that would otherwise surface in
// the middle of a run. Registries must be populated (built-ins and tool
// hooks) before calling it.
func (t *Tool) Validate() []error {
	var errs []error
	add := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", t.File, fmt.Sprintf(format, a...)))
	}
	if !nameRe.MatchString(t.Name) {
		add("name %q must be lowercase letters, digits, '.', '_' or '-'", t.Name)
	}
	if filepath.Base(t.Dir) != t.Name {
		add("name %q should match its folder name %q", t.Name, filepath.Base(t.Dir))
	}
	switch t.Environment.Kind {
	case "host", "setup", "docker", "conda":
	default:
		add("environment.kind must be host, setup, conda or docker (got %q)", t.Environment.Kind)
	}
	if t.Environment.Kind == "docker" && t.Environment.Image == "" {
		add("environment.kind is docker but no environment.image is set")
	}
	if t.Environment.Kind == "conda" && len(t.Environment.Packages) == 0 {
		add("environment.kind conda needs packages (e.g. [\"bwa={{.Version}}\"])")
	}
	if t.Environment.Kind == "setup" && len(t.Environment.Setup) == 0 {
		add("environment.kind is setup but environment.setup is empty")
	}
	if len(t.Tests) > 0 && strings.TrimSpace(t.Command) == "" {
		add("tests are defined but `command:` is empty")
	}
	if t.Source != nil && t.Source.Path == "" && t.Source.Git == "" {
		add("source needs `path:` or `git:`")
	}
	switch t.Static.FailOn {
	case "", "none", "info", "low", "medium", "high", "critical":
	default:
		add("static.fail_on must be one of none, low, medium, high, critical")
	}
	inputs := map[string]bool{}
	for _, in := range t.Inputs {
		if inputs[in.Name] {
			add("duplicate input %q", in.Name)
		}
		inputs[in.Name] = true
	}
	outputs := map[string]bool{}
	for _, o := range t.Outputs {
		if o.Name == "" {
			add("an output has no name")
		}
		if outputs[o.Name] {
			add("duplicate output %q", o.Name)
		}
		outputs[o.Name] = true
		if !KnownFormat(o.Format) {
			add("output %q: unknown format %q (%s, or one registered by a Go hook)", o.Name, o.Format, strings.Join(BuiltinFormats, ", "))
		}
		if o.Convert != nil && o.Convert.Format != "" && !KnownFormat(o.Convert.Format) {
			add("output %q: unknown convert.format %q", o.Name, o.Convert.Format)
		}
		for col, tpl := range o.Derive {
			if !strings.Contains(tpl, "{") {
				add("output %q: derive.%s should reference columns like {chrom}", o.Name, col)
			}
		}
		for col, re := range o.Extract {
			r, err := regexp.Compile(re)
			if err != nil {
				add("output %q: extract.%s: %v", o.Name, col, err)
			} else if r.NumSubexp() < 1 {
				add("output %q: extract.%s needs one (capture group)", o.Name, col)
			}
		}
		if o.Swing != nil {
			for _, e := range []string{o.Swing.Where, o.Swing.Significant} {
				if _, err := sdk.ParseExpr(e); e != "" && err != nil {
					add("output %q swing: %v", o.Name, err)
				}
			}
		}
	}
	// Validate the command template against the declared names.
	if t.Command != "" {
		data := t.Data(t.Versions.Default, "")
		for n := range inputs {
			data.In[n] = "x"
		}
		for _, st := range t.Prepare {
			data.In[st.Name] = "x"
		}
		for n := range outputs {
			data.Out[n] = "x"
		}
		if _, err := Render("command", t.Command, data); err != nil && !strings.Contains(err.Error(), ".Params") && !strings.Contains(err.Error(), ".Vars") {
			add("command: %v", err)
		}
	}
	for i, st := range t.Prepare {
		where := fmt.Sprintf("prepare[%d] (%s)", i, st.Name)
		if st.Name == "" {
			add("%s: needs `name:` (the input it produces)", where)
		}
		n := 0
		for _, set := range []bool{st.Use != "", st.Command != "", st.CWL != nil} {
			if set {
				n++
			}
		}
		if n != 1 {
			add("%s: set exactly one of use, command or cwl", where)
		}
		if st.Use != "" {
			if _, ok := sdk.LookupAdapter(st.Use); !ok {
				add("%s: unknown adapter %q (see `bioaudit adapters`)", where, st.Use)
			}
		}
		if st.CWL != nil {
			for _, e := range ValidateCWLStep(t, st) {
				add("%s: %v", where, e)
			}
		}
	}
	metricNames := map[string]bool{}
	for _, m := range t.Metrics {
		if metricNames[m.Name] {
			add("duplicate metric %q", m.Name)
		}
		metricNames[m.Name] = true
		if !outputs[m.Output] {
			add("metric %q refers to unknown output %q", m.Name, m.Output)
		}
		switch m.Stat {
		case "count", "sum", "mean", "median", "median_abs", "min", "max", "value", "sd", "fraction":
		default:
			add("metric %q: unknown stat %q", m.Name, m.Stat)
		}
		if m.Stat != "count" && m.Stat != "fraction" && m.Column == "" {
			add("metric %q: stat %q needs `column:`", m.Name, m.Stat)
		}
		if _, err := sdk.ParseExpr(m.Where); m.Where != "" && err != nil {
			add("metric %q: %v", m.Name, err)
		}
	}
	testNames := map[string]bool{}
	for _, ts := range t.Tests {
		where := fmt.Sprintf("test %q", ts.Name)
		if ts.Name == "" {
			add("a test has no name")
		}
		if testNames[ts.Name] {
			add("duplicate test name %q", ts.Name)
		}
		testNames[ts.Name] = true
		if ts.Generator == "" && ts.Data == "" {
			add("%s: needs `generator:` or `data:`", where)
		}
		if ts.Generator != "" {
			if _, ok := sdk.LookupGenerator(ts.Generator); !ok {
				add("%s: unknown generator %q (see `bioaudit generators`)", where, ts.Generator)
			}
		}
		switch ts.Expect.Exit {
		case "zero", "nonzero", "any":
		default:
			add("%s: expect.exit must be zero, nonzero or any", where)
		}
		errs = append(errs, validateSteps(t, where, ts.Transforms, "transform")...)
		variants := map[string]bool{}
		for _, v := range ts.Variants {
			variants[v.Name] = true
			errs = append(errs, validateSteps(t, where+" variant "+v.Name, v.Transforms, "transform")...)
		}
		errs = append(errs, validateSteps(t, where, ts.Checks, "check")...)
		for _, c := range ts.Checks {
			if v := c.Args.String("variant", ""); v != "" && !variants[v] {
				add("%s: check %q refers to unknown variant %q", where, c.Type, v)
			}
		}
	}
	errs = append(errs, validateSteps(t, "userdata", t.UserData.Checks, "check")...)
	for _, ki := range t.KnownIssues {
		if ki.ID == "" || len(ki.Checks) == 0 {
			add("known_issues entries need `id:` and `checks:`")
		}
	}
	return errs
}

func validateSteps(t *Tool, where string, steps []Step, kind string) []error {
	var errs []error
	for _, s := range steps {
		ok := false
		if kind == "check" {
			_, ok = sdk.LookupCheck(s.Type)
		} else {
			_, ok = sdk.LookupTransform(s.Type)
		}
		if !ok {
			errs = append(errs, fmt.Errorf("%s:%d: %s: unknown %s type %q (see `bioaudit %ss`)", t.File, s.Line, where, kind, s.Type, kind))
			continue
		}
		if out := s.Args.String("output", ""); out != "" {
			if _, ok := t.Output(out); !ok {
				errs = append(errs, fmt.Errorf("%s:%d: %s: %s %q refers to unknown output %q", t.File, s.Line, where, kind, s.Type, out))
			}
		}
		for _, k := range []string{"where", "significant"} {
			if e := s.Args.String(k, ""); e != "" {
				if _, err := sdk.ParseExpr(e); err != nil {
					errs = append(errs, fmt.Errorf("%s:%d: %s: %v", t.File, s.Line, where, err))
				}
			}
		}
		switch s.OnFail {
		case "", "fail", "warn":
		default:
			errs = append(errs, fmt.Errorf("%s:%d: on_fail must be fail or warn", t.File, s.Line))
		}
	}
	return errs
}

// TemplateData is available inside command, setup, image and source
// templates.
type TemplateData struct {
	Version   string
	Tool      string
	ToolDir   string
	EnvDir    string
	WorkDir   string
	InDir     string
	OutDir    string
	SourceDir string
	OutFile   string
	Target    string // prepare/convert: where the result goes
	Path      string // convert: the original output
	Vars      map[string]string
	In        map[string]string
	Out       map[string]string
	Params    map[string]any
}

// PreparedBy reports whether a prepare step produces the named input.
func (t *Tool) PreparedBy(name string) bool {
	for _, st := range t.Prepare {
		if st.Name == name {
			return true
		}
		if st.CWL != nil {
			for _, n := range st.CWL.Outputs {
				if n == name {
					return true
				}
			}
		}
	}
	return false
}

// BuiltinFormats are the output formats bioaudit parses itself.
var BuiltinFormats = []string{"tsv", "csv", "bed", "vcf", "sam", "text", "json", "picard_metrics", "fastq"}

// KnownFormat reports whether an output format is built in or registered.
func KnownFormat(f string) bool {
	for _, b := range BuiltinFormats {
		if b == f {
			return true
		}
	}
	_, ok := sdk.LookupFormat(f)
	return ok
}

// VarsFor returns the per-version template variables.
func (t *Tool) VarsFor(version string) map[string]string {
	out := map[string]string{}
	for k, v := range t.Versions.Vars["*"] {
		out[k] = v
	}
	for k, v := range t.Versions.Vars[version] {
		out[k] = v
	}
	return out
}

// Data returns template data pre-filled for a tool version.
func (t *Tool) Data(version, envDir string) TemplateData {
	return TemplateData{Version: version, Tool: t.Name, ToolDir: t.Dir, EnvDir: envDir, Vars: t.VarsFor(version),
		In: map[string]string{}, Out: map[string]string{}, Params: map[string]any{}}
}

// Render executes a template string; missing keys are errors.
func Render(name, text string, data TemplateData) (string, error) {
	tpl, err := template.New(name).Option("missingkey=error").Funcs(template.FuncMap{
		"q":         shellQuote,
		"hasSuffix": strings.HasSuffix,
		"hasPrefix": strings.HasPrefix,
		// param "name" "default": a test parameter, or the default when unset
		"param": func(name, def string) string {
			if v, ok := data.Params[name]; ok && v != nil && fmt.Sprint(v) != "" {
				return fmt.Sprint(v)
			}
			return def
		},
		// pick VALUE "a=x" "b=y": maps a value to a word (e.g. strandedness to a flag)
		"pick": func(v string, pairs ...string) (string, error) {
			for _, p := range pairs {
				if k, out, ok := strings.Cut(p, "="); ok && k == v {
					return out, nil
				}
			}
			return "", fmt.Errorf("pick: no entry for %q in %v", v, pairs)
		},
	}).Parse(text)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := tpl.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// LoadDataset reads a user dataset folder.
func LoadDataset(dir string) (*Dataset, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var d Dataset
	file := filepath.Join(abs, "dataset.yaml")
	if _, err := os.Stat(file); err == nil {
		if err := yamlx.UnmarshalFile(file, &d); err != nil {
			return nil, err
		}
	}
	d.Dir = abs
	if d.Name == "" {
		d.Name = filepath.Base(abs)
	}
	return &d, nil
}
