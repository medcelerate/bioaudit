// Package spec defines tool.yaml, the file that describes one tool under
// audit: how to install each version, how to run it, what goes in and out,
// how to fetch its source for static analysis, and which tests to run.
// See docs/spec-reference.md for the user-facing reference.
package spec

import (
	"fmt"
	"time"

	"github.com/medcelerate/bioaudit/internal/yamlx"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// Tool is the content of tools/<name>/tool.yaml.
type Tool struct {
	Name        string   `yaml:"name"`
	Title       string   `yaml:"title"`
	Description string   `yaml:"description"`
	Homepage    string   `yaml:"homepage"`
	Language    string   `yaml:"language"` // main source language, e.g. python, r, c, cpp
	Tags        []string `yaml:"tags"`
	Maintainers []string `yaml:"maintainers"`

	Versions    Versions    `yaml:"versions"`
	Environment Environment `yaml:"environment"`
	Source      *Source     `yaml:"source"`
	Static      Static      `yaml:"static"`

	Command string        `yaml:"command"`
	Timeout time.Duration `yaml:"timeout"`

	// Prepare turns generated (or user) files into what the tool needs:
	// sorting/indexing, sequence dictionaries, genome indexes, format
	// conversion. Steps run in order, in the tool's environment, for every
	// test and variant (after transforms).
	Prepare []PrepareStep `yaml:"prepare"`

	Inputs  []Input  `yaml:"inputs"`
	Outputs []Output `yaml:"outputs"`
	Metrics []Metric `yaml:"metrics"`
	Tests   []Test   `yaml:"tests"`

	UserData    UserData     `yaml:"userdata"`
	KnownIssues []KnownIssue `yaml:"known_issues"`

	Dir  string `yaml:"-"` // folder containing tool.yaml
	File string `yaml:"-"`
}

// Versions lists the versions to audit.
type Versions struct {
	// Default is used when no --version is given.
	Default string `yaml:"default"`
	// Matrix is every version to run with --all-versions, oldest first.
	Matrix []string `yaml:"matrix"`
	// Detect discovers the installed version of a host tool.
	Detect *Detect `yaml:"detect"`
	// Vars are per-version template variables, available as {{.Vars.name}}
	// (e.g. the Bioconductor release or docker tag of each version).
	Vars map[string]map[string]string `yaml:"vars"`
}

// Detect runs a command and extracts the version with a regex (first group).
type Detect struct {
	Command string `yaml:"command"`
	Regex   string `yaml:"regex"`
}

// Environment says how to provide a given version of the tool.
type Environment struct {
	// Kind: "host" (tool already on PATH), "setup" (run Setup commands once
	// per version into a cached EnvDir), "conda" (install Packages from
	// conda-forge + bioconda into a cached EnvDir, put on PATH) or "docker"
	// (run inside Image).
	Kind  string   `yaml:"kind"`
	Setup []string `yaml:"setup"`
	// Packages for kind conda, e.g. ["bwa={{.Version}}", "samtools=1.21"].
	Packages []string          `yaml:"packages"`
	Channels []string          `yaml:"channels"` // default: conda-forge, bioconda
	Check    string            `yaml:"check"`    // optional readiness probe
	Image    string            `yaml:"image"`    // docker image, may use {{.Version}}
	Env      map[string]string `yaml:"env"`      // extra environment variables
}

// Source tells static analysis where the tool's code is.
type Source struct {
	Path    string            `yaml:"path"` // local path (relative to the tool folder) or glob, may use {{.EnvDir}}
	Git     string            `yaml:"git"`  // repository URL
	Ref     string            `yaml:"ref"`  // tag/branch/commit, may use {{.Version}}
	Refs    map[string]string `yaml:"refs"` // explicit version -> ref overrides
	Include []string          `yaml:"include"`
	Exclude []string          `yaml:"exclude"`
	// Sparse checks out only these folders (large repos, e.g. with binaries).
	Sparse []string `yaml:"sparse"`
}

// Static configures static analysis.
type Static struct {
	Disabled  bool       `yaml:"disabled"`
	Rules     []string   `yaml:"rules"`   // extra rule folders (relative to tool folder); built-ins always load
	Disable   []string   `yaml:"disable"` // rule IDs to turn off
	Languages []string   `yaml:"languages"`
	External  []External `yaml:"external"`
	// FailOn: findings at or above this severity make the static verdict
	// FAIL (default "none": findings are WARN).
	FailOn string `yaml:"fail_on"`
}

// External is a third-party analyzer whose output is SARIF.
type External struct {
	Name     string `yaml:"name"`
	Command  string `yaml:"command"` // may use {{.SourceDir}}, {{.OutFile}}
	Optional bool   `yaml:"optional"`
}

// Input is one input file the tool consumes.
type Input struct {
	Name        string `yaml:"name"`
	Format      string `yaml:"format"`
	Description string `yaml:"description"`
}

// PrepareStep is one input preparation step. Exactly one of Use, Command
// or CWL is set.
type PrepareStep struct {
	// Name is the input the step produces: an existing input is replaced,
	// a new name becomes an extra input (e.g. genome_index).
	Name string `yaml:"name"`
	// Use runs a native adapter (bioaudit adapters), reading From
	// (default: Name).
	Use  string         `yaml:"use"`
	From string         `yaml:"from"`
	Args map[string]any `yaml:"args"`
	// Command runs in the tool environment; {{.Target}} is where the result
	// must go: a folder, or {{.Target}} = folder/<produces> when set.
	Command  string `yaml:"command"`
	Produces string `yaml:"produces"`
	// CWL runs a CWL CommandLineTool/Workflow (path relative to the tool
	// folder) with a CWL runner.
	CWL *CWLStep `yaml:"cwl"`
	// Outputs: for CWL steps producing several inputs, cwl_output -> input name
	// (Name is used for a single output).
	Timeout time.Duration `yaml:"timeout"`
}

// CWLStep runs a CWL document as a preprocessor.
type CWLStep struct {
	File string `yaml:"file"`
	// Inputs maps CWL input ids to values: "{{.In.reads}}" style templates
	// for File/Directory inputs, or literals (strings, numbers, booleans).
	Inputs map[string]any `yaml:"inputs"`
	// Outputs maps CWL output ids to bioaudit input names.
	Outputs map[string]string `yaml:"outputs"`
	// Runner command (default "cwltool"); Args are added before the
	// document, e.g. ["--no-container"].
	Runner string   `yaml:"runner"`
	Args   []string `yaml:"args"`
}

// Convert turns a binary or awkward output into something parseable.
type Convert struct {
	// Command runs in the tool environment: {{.Path}} is the original
	// output, {{.Target}} the file to write.
	Command string `yaml:"command"`
	Format  string `yaml:"format"` // format of the converted file (default tsv)
}

// Output is one output the tool produces.
type Output struct {
	Name    string   `yaml:"name"`
	File    string   `yaml:"file"`   // file name in the output folder
	Stdout  bool     `yaml:"stdout"` // capture standard output as this output
	Format  string   `yaml:"format"` // tsv | csv | bed | vcf | text | json
	Key     string   `yaml:"key"`    // row key column (joins with truth/baselines)
	NoHead  bool     `yaml:"no_header"`
	Columns []string `yaml:"columns"` // names (for header-less files) or renames
	Comment string   `yaml:"comment"`
	// Extract turns text output into a one-row table: column -> regex with
	// one capture group.
	Extract map[string]string `yaml:"extract"`
	Swing   *SwingSpec        `yaml:"swing"`
	// Convert runs a command on the raw output before parsing (e.g. BAM to
	// SAM, or a tool's own table exporter).
	Convert *Convert `yaml:"convert"`
	// Derive adds columns built from others: id: "{chrom}:{start}-{end}".
	Derive map[string]string `yaml:"derive"`
	// Args are passed to registered (custom) formats.
	Args map[string]any `yaml:"args"`
}

// SwingSpec configures cross-version swing detection for an output.
type SwingSpec struct {
	Columns     []string `yaml:"columns"`     // numeric columns to compare (default: all numeric)
	Where       string   `yaml:"where"`       // only compare these rows
	Significant string   `yaml:"significant"` // rows whose sign flips matter most
	Z           float64  `yaml:"z"`           // robust-z threshold (default 6)
	MinEffect   float64  `yaml:"min_effect"`  // ignore sign flips smaller than this
	RelTol      float64  `yaml:"rel_tol"`     // material change: fraction of the value (default 0.1)
	AbsTol      float64  `yaml:"abs_tol"`     // material change: absolute (default 5% of the column MAD)
	Disabled    bool     `yaml:"disabled"`
}

// Metric is a number computed from an output and tracked across versions.
type Metric struct {
	Name   string `yaml:"name"`
	Output string `yaml:"output"`
	Column string `yaml:"column"`
	// Stat: count | sum | mean | median | median_abs | min | max | value
	Stat  string `yaml:"stat"`
	Where string `yaml:"where"`
}

// Test is one dynamic test case.
type Test struct {
	Name        string         `yaml:"name"`
	Description string         `yaml:"description"`
	Generator   string         `yaml:"generator"`
	Params      map[string]any `yaml:"params"`
	Seeds       []int          `yaml:"seeds"` // run once per seed (overrides params.seed)
	Data        string         `yaml:"data"`  // fixed dataset folder instead of a generator
	// Map renames generator outputs to tool inputs: tool_input: generator_output.
	Map        map[string]string `yaml:"map"`
	Transforms []Step            `yaml:"transforms"`
	Variants   []Variant         `yaml:"variants"`
	Expect     Expect            `yaml:"expect"`
	Checks     []Step            `yaml:"checks"`
	// Deterministic runs the tool twice and requires identical outputs.
	Deterministic bool          `yaml:"deterministic"`
	Timeout       time.Duration `yaml:"timeout"`
	Tags          []string      `yaml:"tags"`
}

// Variant is a transformed copy of a test's inputs, run alongside the base
// inputs for metamorphic checks (e.g. swap group labels -> LFC negates).
type Variant struct {
	Name       string `yaml:"name"`
	Transforms []Step `yaml:"transforms"`
}

// Expect states the expected process outcome.
type Expect struct {
	Exit string `yaml:"exit"` // zero (default) | nonzero | any
	// OnUnexpected: status when the exit expectation is not met (fail|warn).
	OnUnexpected string `yaml:"on_unexpected"`
}

// Step is a check or transform: `type` plus free-form arguments.
type Step struct {
	Type        string
	ID          string
	Description string
	// OnFail downgrades failures: "warn" turns FAIL into WARN.
	OnFail string
	Args   sdk.Args
	Line   int
}

// UnmarshalYAML collects everything except type/id/description/on_fail
// into Args, so checks can take any parameters.
func (s *Step) UnmarshalYAML(n *yamlx.Node) error {
	if n.Kind == yamlx.ScalarNode { // shorthand: "- no_missing"
		s.Type = n.Value
		s.Args = sdk.Args{}
		s.Line = n.Line
		return nil
	}
	if n.Kind != yamlx.MapNode {
		return fmt.Errorf("expected a mapping with a `type:` key")
	}
	s.Args = sdk.Args{}
	s.Line = n.Line
	for _, k := range n.Keys {
		v := n.Map[k]
		switch k {
		case "type":
			s.Type = v.Value
		case "id":
			s.ID = v.Value
		case "description":
			s.Description = v.Value
		case "on_fail":
			s.OnFail = v.Value
		default:
			s.Args[k] = yamlx.ToAny(v)
		}
	}
	if s.Type == "" {
		return fmt.Errorf("missing `type:`")
	}
	return nil
}

// UserData configures verification of user-supplied datasets.
type UserData struct {
	// Dir holds one folder per dataset (default "userdata").
	Dir string `yaml:"dir"`
	// Checks run on every user dataset (no ground truth available, so use
	// oracle-free checks: ranges, consistency, metamorphic relations).
	Checks   []Step    `yaml:"checks"`
	Variants []Variant `yaml:"variants"`
}

// KnownIssue documents a confirmed bug so the matching check is reported
// as XFAIL instead of failing the run (and XPASS if it stops reproducing).
type KnownIssue struct {
	ID    string `yaml:"id"`
	Title string `yaml:"title"`
	// Checks are "test/check-id" patterns (glob: * matches anything).
	Checks   []string `yaml:"checks"`
	URL      string   `yaml:"url"`
	Versions []string `yaml:"versions"` // affected versions (empty = all)
	Notes    string   `yaml:"notes"`
}

// Dataset is userdata/<name>/dataset.yaml.
type Dataset struct {
	Name        string            `yaml:"name"`
	Description string            `yaml:"description"`
	Inputs      map[string]string `yaml:"inputs"` // tool input -> file (relative to dataset folder)
	Truth       string            `yaml:"truth"`  // optional truth table
	TruthKey    string            `yaml:"truth_key"`
	Params      map[string]any    `yaml:"params"`
	Dir         string            `yaml:"-"`
}
