package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/internal/swing"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// TestResult is the outcome of one test execution (one seed / dataset).
type TestResult struct {
	Name        string             `json:"name"`
	Base        string             `json:"base"` // test name without seed suffix
	Kind        string             `json:"kind"` // mock | data | userdata
	Description string             `json:"description,omitempty"`
	Generator   string             `json:"generator,omitempty"`
	Params      map[string]any     `json:"params,omitempty"`
	Seed        int                `json:"seed,omitempty"`
	Dataset     string             `json:"dataset,omitempty"`
	Status      sdk.Status         `json:"status"`
	Exec        *ExecResult        `json:"exec,omitempty"`
	Variants    []VariantRun       `json:"variants,omitempty"`
	Checks      []sdk.CheckResult  `json:"checks"`
	Metrics     []Metric           `json:"metrics,omitempty"`
	Digests     map[string]string  `json:"digests,omitempty"`
	Rows        map[string]int     `json:"rows,omitempty"`
	Truth       map[string]float64 `json:"truth_scalars,omitempty"`
	Dir         string             `json:"dir"`
	Error       string             `json:"error,omitempty"`
	Duration    time.Duration      `json:"duration_ns"`
	Baseline    string             `json:"baseline_version,omitempty"`

	Outputs map[string]*sdk.Table `json:"-"`
	Keys    map[string]string     `json:"-"`
}

// VariantRun records a metamorphic variant execution.
type VariantRun struct {
	Name string      `json:"name"`
	Exec *ExecResult `json:"exec"`
}

// Metric is a named value.
type Metric struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// Runner executes tests for one tool version.
type Runner struct {
	Tool    *spec.Tool
	Env     *Env
	RunDir  string
	Log     io.Writer
	Verbose bool
	// Baseline returns outputs of the same test from another version.
	Baseline func(test string) (map[string]*sdk.Table, string)
}

// Job describes one test to run.
type Job struct {
	Test    spec.Test
	Seed    int
	Dataset *spec.Dataset // set for data/userdata tests
	Kind    string
}

// Expand turns tool tests into jobs (one per seed).
func Expand(t *spec.Tool, only []string) []Job {
	keep := func(name string) bool {
		if len(only) == 0 {
			return true
		}
		for _, o := range only {
			if ok, _ := filepath.Match(o, name); ok || o == name {
				return true
			}
		}
		return false
	}
	var jobs []Job
	for _, ts := range t.Tests {
		if !keep(ts.Name) {
			continue
		}
		if ts.Data != "" {
			dir := ts.Data
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(t.Dir, dir)
			}
			ds, err := spec.LoadDataset(dir)
			if err != nil {
				ds = &spec.Dataset{Name: ts.Name, Dir: dir}
			}
			jobs = append(jobs, Job{Test: ts, Dataset: ds, Kind: "data"})
			continue
		}
		if len(ts.Seeds) == 0 {
			seed := int(sdk.Args(ts.Params).Float("seed", 1))
			jobs = append(jobs, Job{Test: ts, Seed: seed, Kind: "mock"})
			continue
		}
		for _, s := range ts.Seeds {
			jobs = append(jobs, Job{Test: ts, Seed: s, Kind: "mock"})
		}
	}
	return jobs
}

func (j Job) name() string {
	if len(j.Test.Seeds) > 1 {
		return fmt.Sprintf("%s#seed%d", j.Test.Name, j.Seed)
	}
	if j.Kind == "userdata" {
		return "userdata:" + j.Dataset.Name
	}
	return j.Test.Name
}

// Run executes one job.
func (r *Runner) Run(job Job) *TestResult {
	ts := job.Test
	start := time.Now()
	res := &TestResult{Name: job.name(), Base: ts.Name, Kind: job.Kind, Description: ts.Description,
		Generator: ts.Generator, Params: ts.Params, Seed: job.Seed, Status: sdk.Pass, Digests: map[string]string{}, Rows: map[string]int{}}
	if job.Dataset != nil {
		res.Dataset = job.Dataset.Name
		res.Seed = 0
	}
	defer func() { res.Duration = time.Since(start) }()
	dir := filepath.Join(r.RunDir, "tests", safeName(res.Name))
	res.Dir = dir
	fail := func(format string, a ...any) *TestResult {
		res.Status = sdk.Error
		res.Error = fmt.Sprintf(format, a...)
		return res
	}
	inDir := filepath.Join(dir, "input")
	for _, d := range []string{inDir, filepath.Join(dir, "output"), filepath.Join(dir, "truth")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fail("%v", err)
		}
	}

	// 1. data: generate or load
	params := sdk.Args(ts.Params).Merge(sdk.Args{"seed": int64(job.Seed)})
	var gen *sdk.GenResult
	if job.Dataset != nil {
		g, err := loadDataset(r.Tool, job.Dataset)
		if err != nil {
			return fail("dataset %s: %v", job.Dataset.Name, err)
		}
		gen = g
		params = sdk.Args(job.Dataset.Params)
	} else {
		g, ok := sdk.LookupGenerator(ts.Generator)
		if !ok {
			return fail("unknown generator %q", ts.Generator)
		}
		out, err := g.Fn(&sdk.GenContext{OutDir: inDir, Params: params, Seed: uint64(job.Seed)})
		if err != nil {
			return fail("generator %s: %v", ts.Generator, err)
		}
		gen = out
	}
	res.Truth = gen.Scalars
	if gen.Truth != nil {
		gen.Truth.WriteTSV(filepath.Join(dir, "truth", "truth.tsv"))
	}
	for name, tt := range gen.Tables {
		tt.Table.WriteTSV(filepath.Join(dir, "truth", safeName(name)+".tsv"))
	}
	if b, err := json.MarshalIndent(gen.Scalars, "", "  "); err == nil {
		os.WriteFile(filepath.Join(dir, "truth", "truth.json"), b, 0o644)
	}

	// 2. map generator outputs to tool inputs
	files := map[string]string{}
	for _, in := range r.Tool.Inputs {
		src := in.Name
		if m, ok := ts.Map[in.Name]; ok {
			src = m
		}
		p, ok := gen.Files[src]
		if !ok && r.preparedBy(in.Name) {
			continue // created by a prepare step
		}
		if !ok {
			have := make([]string, 0, len(gen.Files))
			for k := range gen.Files {
				have = append(have, k)
			}
			sort.Strings(have)
			return fail("tool input %q has no data (data provides: %s); add `map: {%s: <name>}`", in.Name, strings.Join(have, ", "), in.Name)
		}
		files[in.Name] = p
	}

	for name, p := range gen.Files { // undeclared extras stay available to prepare steps
		if _, ok := files[name]; !ok {
			files[name] = p
		}
	}

	// 3. test-level transforms (e.g. corruption for negative tests)
	files, err := applyTransforms(ts.Transforms, files, filepath.Join(dir, "transformed"), job.Seed)
	if err != nil {
		return fail("%v", err)
	}

	// 4. run the tool
	outDir := filepath.Join(dir, "output")
	ex, outPaths, err := r.execute(files, outDir, params, ts.Timeout)
	if err != nil {
		return fail("%v", err)
	}
	res.Exec = &ex
	if ex.TimedOut || ex.Err != "" {
		res.Status = sdk.Error
		res.Checks = append(res.Checks, sdk.CheckResult{ID: "exit_status", Type: "process", Status: sdk.Error,
			Message: "tool did not run: " + ex.Err, Observed: fmt.Sprintf("exit %d", ex.ExitCode)})
		return res
	}
	exitCheck := sdk.CheckResult{ID: "exit_status", Type: "process", Observed: fmt.Sprintf("exit %d", ex.ExitCode)}
	switch ts.Expect.Exit {
	case "nonzero":
		exitCheck.Expected = "non-zero exit (input is invalid)"
		if ex.ExitCode != 0 {
			exitCheck.Status, exitCheck.Message = sdk.Pass, "tool rejected invalid input"
		} else {
			exitCheck.Status, exitCheck.Message = sdk.Fail, "tool silently accepted invalid input (exit 0)"
			if ts.Expect.OnUnexpected == "warn" {
				exitCheck.Status = sdk.Warn
			}
		}
	case "any":
		exitCheck.Expected = "any"
		exitCheck.Status, exitCheck.Message = sdk.Pass, "exit status not checked"
	default:
		exitCheck.Expected = "exit 0"
		if ex.ExitCode == 0 {
			exitCheck.Status, exitCheck.Message = sdk.Pass, "tool succeeded"
		} else {
			exitCheck.Status, exitCheck.Message = sdk.Fail, "tool failed: "+lastLines(ex.StderrTail, 3)
		}
	}
	res.Checks = append(res.Checks, exitCheck)
	if ex.ExitCode != 0 {
		res.Status = sdk.Worst(sdk.Pass, exitCheck.Status)
		return res // nothing to parse
	}

	// 5. parse outputs
	outputs, keys, presence := r.parseOutputs(outPaths, res)
	res.Checks = append(res.Checks, presence)
	res.Outputs, res.Keys = outputs, keys

	// 6. metrics
	metrics := map[string]float64{}
	for _, m := range r.Tool.Metrics {
		v, err := ComputeMetric(m, outputs)
		if err != nil {
			continue
		}
		metrics[m.Name] = v
		res.Metrics = append(res.Metrics, Metric{m.Name, v})
	}

	// 7. variants (metamorphic) and determinism
	related := map[string]map[string]*sdk.Table{}
	for _, v := range ts.Variants {
		vdir := filepath.Join(dir, "variants", safeName(v.Name))
		vfiles, err := applyTransforms(v.Transforms, files, filepath.Join(vdir, "input"), job.Seed+1)
		if err != nil {
			res.Checks = append(res.Checks, sdk.CheckResult{ID: "variant:" + v.Name, Type: "variant", Status: sdk.Error, Message: err.Error()})
			continue
		}
		vex, vpaths, err := r.execute(vfiles, filepath.Join(vdir, "output"), params, ts.Timeout)
		res.Variants = append(res.Variants, VariantRun{v.Name, &vex})
		if err != nil || vex.ExitCode != 0 {
			msg := fmt.Sprintf("variant %q failed (exit %d): %s", v.Name, vex.ExitCode, lastLines(vex.StderrTail, 3))
			if err != nil {
				msg = err.Error()
			}
			res.Checks = append(res.Checks, sdk.CheckResult{ID: "variant:" + v.Name, Type: "variant", Status: sdk.Fail, Message: msg})
			continue
		}
		vo := map[string]*sdk.Table{}
		for name, p := range vpaths {
			o, _ := r.Tool.Output(name)
			if t, err := r.loadOutput(o, p); err == nil {
				vo[name] = t
			}
		}
		related[v.Name] = vo
	}
	if ts.Deterministic {
		rdir := filepath.Join(dir, "rerun")
		rex, rpaths, err := r.execute(files, rdir, params, ts.Timeout)
		c := sdk.CheckResult{ID: "deterministic", Type: "deterministic", Expected: "identical outputs on rerun"}
		switch {
		case err != nil || rex.ExitCode != 0:
			c.Status, c.Message = sdk.Fail, "rerun failed"
		default:
			// compare parsed content (order-insensitive), so timestamps or
			// command lines in headers do not count as differences
			var diff []string
			for name, p := range outPaths {
				o, _ := r.Tool.Output(name)
				a, errA := r.loadOutput(o, p)
				b, errB := r.loadOutput(o, rpaths[name])
				if errA != nil || errB != nil || TableDigest(a) != TableDigest(b) {
					diff = append(diff, name)
				}
			}
			sort.Strings(diff)
			if len(diff) == 0 {
				c.Status, c.Message, c.Observed = sdk.Pass, "outputs identical on rerun", "identical"
			} else {
				c.Status, c.Message, c.Observed = sdk.Fail, "outputs differ between identical runs: "+strings.Join(diff, ", "), "different"
			}
		}
		res.Checks = append(res.Checks, c)
	}

	// 8. checks
	ctx := &sdk.CheckContext{Tool: r.Tool.Name, Version: r.Env.Version, Test: res.Name, WorkDir: dir,
		Outputs: outputs, Keys: keys, Truth: gen.Truth, TruthKey: gen.TruthKey, TruthScalars: gen.Scalars, TruthTables: gen.Tables,
		Params: params, Metrics: metrics, Related: related}
	if r.Baseline != nil {
		ctx.Baseline, ctx.BaselineVersion = r.Baseline(res.Name)
	}
	if presence.Status == sdk.Pass {
		res.Checks = append(res.Checks, RunChecks(ctx, ts.Checks)...)
	} else {
		for _, s := range ts.Checks {
			res.Checks = append(res.Checks, sdk.CheckResult{ID: checkID(s), Type: s.Type, Status: sdk.Skip, Message: "outputs missing"})
		}
	}

	// 9. cross-version swing
	if ctx.Baseline != nil {
		res.Baseline = ctx.BaselineVersion
		for _, o := range r.Tool.Outputs {
			cur, ok1 := outputs[o.Name]
			base, ok2 := ctx.Baseline[o.Name]
			if ok1 && ok2 {
				res.Checks = append(res.Checks, swing.Compare(o.Name, cur, base, o.Key, o.Swing, r.Env.Version, ctx.BaselineVersion)...)
			}
		}
	}
	for _, c := range res.Checks {
		res.Status = sdk.Worst(res.Status, c.Status)
	}
	return res
}

func (r *Runner) preparedBy(name string) bool { return r.Tool.PreparedBy(name) }

// loadOutput converts (if configured), parses and derives columns.
func (r *Runner) loadOutput(o *spec.Output, path string) (*sdk.Table, error) {
	if o.Convert != nil {
		conv, err := r.convertOutput(o, path)
		if err != nil {
			return nil, err
		}
		oc := *o
		oc.Format = o.Convert.Format
		if oc.Format == "" {
			oc.Format = "tsv"
		}
		oc.Convert = nil
		return ParseOutput(&oc, conv)
	}
	return ParseOutput(o, path)
}

// RunChecks evaluates check steps (assigning IDs, applying on_fail).
func RunChecks(ctx *sdk.CheckContext, steps []spec.Step) []sdk.CheckResult {
	var out []sdk.CheckResult
	used := map[string]int{}
	for _, s := range steps {
		id := checkID(s)
		used[id]++
		if used[id] > 1 {
			id = fmt.Sprintf("%s#%d", id, used[id])
		}
		info, ok := sdk.LookupCheck(s.Type)
		var c sdk.CheckResult
		if !ok {
			c = sdk.Errorf("unknown check type %q", s.Type)
		} else {
			c = safeCheck(info.Fn, ctx, s.Args)
		}
		c.ID, c.Type = id, s.Type
		if s.Description != "" {
			c.Description = s.Description
		} else if c.Description == "" && ok {
			c.Description = info.Doc
		}
		if s.OnFail == "warn" && c.Status == sdk.Fail {
			c.Status = sdk.Warn
			c.Message += " (downgraded to WARN by on_fail)"
		}
		out = append(out, c)
	}
	return out
}

func safeCheck(fn sdk.CheckFunc, ctx *sdk.CheckContext, a sdk.Args) (res sdk.CheckResult) {
	defer func() {
		if p := recover(); p != nil {
			res = sdk.Errorf("check panicked: %v", p)
		}
	}()
	return fn(ctx, a)
}

func checkID(s spec.Step) string {
	if s.ID != "" {
		return s.ID
	}
	for _, k := range []string{"column", "variant", "estimate", "b"} {
		if v := s.Args.String(k, ""); v != "" {
			return s.Type + ":" + v
		}
	}
	return s.Type
}

func (r *Runner) execute(files map[string]string, outDir string, params sdk.Args, timeout time.Duration) (ExecResult, map[string]string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return ExecResult{}, nil, err
	}
	data := r.Tool.Data(r.Env.Version, r.Env.Dir)
	data.WorkDir, data.OutDir, data.In, data.Params = filepath.Dir(outDir), outDir, files, params
	stdoutPath := filepath.Join(outDir, "stdout.txt")
	outPaths := map[string]string{}
	for _, o := range r.Tool.Outputs {
		p := filepath.Join(outDir, o.File)
		if o.Stdout {
			p = stdoutPath
		}
		data.Out[o.Name] = p
		outPaths[o.Name] = p
	}
	if len(files) > 0 {
		for _, p := range files {
			data.InDir = filepath.Dir(p)
			break
		}
	}
	prepared, err := r.prepare(files, filepath.Join(filepath.Dir(outDir), "prepared-"+filepath.Base(outDir)), params)
	if err != nil {
		var pe *prepareError
		if errors.As(err, &pe) {
			res := pe.res
			if res.ExitCode == 0 {
				res.ExitCode = 1
			}
			res.Command = "prepare " + pe.step + ": " + res.Command
			res.StderrTail = strings.TrimSpace(pe.Error() + "\n" + res.StderrTail)
			return res, outPaths, nil
		}
		return ExecResult{}, nil, err
	}
	data.In = prepared
	for _, p := range prepared {
		data.InDir = filepath.Dir(p)
		break
	}
	cmdline, err := spec.Render("command", r.Tool.Command, data)
	if err != nil {
		return ExecResult{}, nil, fmt.Errorf("command template: %v", err)
	}
	if timeout == 0 {
		timeout = r.Tool.Timeout
	}
	if r.Verbose {
		fmt.Fprintf(r.Log, "      $ %s\n", cmdline)
	}
	os.WriteFile(filepath.Join(filepath.Dir(outDir), "command-"+filepath.Base(outDir)+".sh"),
		[]byte("#!/usr/bin/env bash\n# re-run this tool invocation exactly as bioaudit did\ncd "+shellQuote(filepath.Dir(outDir))+"\n"+cmdline+"\n"), 0o755)
	ex := r.Env.Run(cmdline, filepath.Dir(outDir), stdoutPath, filepath.Join(outDir, "stderr.txt"), timeout, mountsFor(prepared)...)
	return ex, outPaths, nil
}

func (r *Runner) parseOutputs(paths map[string]string, res *TestResult) (map[string]*sdk.Table, map[string]string, sdk.CheckResult) {
	outputs := map[string]*sdk.Table{}
	keys := map[string]string{}
	presence := sdk.CheckResult{ID: "outputs_present", Type: "process", Status: sdk.Pass, Expected: "all declared outputs parse"}
	var missing []string
	for _, o := range r.Tool.Outputs {
		o := o
		keys[o.Name] = o.Key
		p := paths[o.Name]
		if _, err := os.Stat(p); err != nil {
			missing = append(missing, o.Name+" (not created)")
			continue
		}
		t, err := r.loadOutput(&o, p)
		if err != nil {
			missing = append(missing, fmt.Sprintf("%s (%v)", o.Name, err))
			continue
		}
		if o.Key != "" && !t.Has(o.Key) {
			missing = append(missing, fmt.Sprintf("%s (no key column %q; columns: %s)", o.Name, o.Key, strings.Join(t.Columns, ", ")))
			continue
		}
		outputs[o.Name] = t
		res.Digests[o.Name] = TableDigest(t)
		res.Rows[o.Name] = t.Len()
	}
	if len(missing) > 0 {
		presence.Status = sdk.Fail
		presence.Message = "outputs missing or unreadable: " + strings.Join(missing, "; ")
		presence.Observed = fmt.Sprintf("%d missing", len(missing))
	} else {
		presence.Message = fmt.Sprintf("%d output(s) parsed", len(outputs))
		presence.Observed = "all present"
	}
	return outputs, keys, presence
}

func applyTransforms(steps []spec.Step, files map[string]string, dir string, seed int) (map[string]string, error) {
	for i, s := range steps {
		info, ok := sdk.LookupTransform(s.Type)
		if !ok {
			return nil, fmt.Errorf("unknown transform %q", s.Type)
		}
		out := filepath.Join(dir, fmt.Sprintf("%d-%s", i+1, safeName(s.Type)))
		if err := os.MkdirAll(out, 0o755); err != nil {
			return nil, err
		}
		nf, err := info.Fn(&sdk.TransformContext{Files: files, OutDir: out, Args: s.Args, Seed: uint64(seed + 1000*(i+1))})
		if err != nil {
			return nil, fmt.Errorf("transform %s: %v", s.Type, err)
		}
		files = nf
	}
	return files, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// loadDataset maps a dataset folder to tool inputs.
func loadDataset(t *spec.Tool, ds *spec.Dataset) (*sdk.GenResult, error) {
	g := &sdk.GenResult{Files: map[string]string{}, Scalars: map[string]float64{}}
	entries, _ := os.ReadDir(ds.Dir)
	for _, in := range t.Inputs {
		if f, ok := ds.Inputs[in.Name]; ok {
			p := f
			if !filepath.IsAbs(p) {
				p = filepath.Join(ds.Dir, f)
			}
			if _, err := os.Stat(p); err != nil {
				return nil, fmt.Errorf("input %s: %v", in.Name, err)
			}
			g.Files[in.Name] = p
			continue
		}
		// convention: a file named <input>.<ext>
		best := ""
		for _, e := range entries { // reads.bam beats reads.bam.bai
			stem := strings.SplitN(e.Name(), ".", 2)[0]
			if stem == in.Name && (best == "" || len(e.Name()) < len(best)) {
				best = e.Name()
			}
		}
		if best != "" {
			g.Files[in.Name] = filepath.Join(ds.Dir, best)
		}
		if _, ok := g.Files[in.Name]; !ok && t.PreparedBy(in.Name) {
			continue
		}
		if _, ok := g.Files[in.Name]; !ok {
			return nil, fmt.Errorf("no file for input %q: add %s.<ext> or list it under inputs: in dataset.yaml", in.Name, in.Name)
		}
	}
	if ds.Truth != "" {
		p := ds.Truth
		if !filepath.IsAbs(p) {
			p = filepath.Join(ds.Dir, p)
		}
		if strings.HasSuffix(p, ".vcf") || strings.HasSuffix(p, ".vcf.gz") {
			// truth variants (e.g. a GIAB benchmark VCF): keyed CHROM:POS:REF:ALT
			tt, err := ParseOutput(&spec.Output{Name: "truth", Format: "vcf"}, p)
			if err != nil {
				return nil, err
			}
			g.Truth, g.TruthKey = tt, "id"
		} else {
			tt, err := sdk.ReadDelimited("truth", p, sdk.ReadOptions{Delimiter: delimFor(p)})
			if err != nil {
				return nil, err
			}
			g.Truth = tt
			g.TruthKey = ds.TruthKey
			if g.TruthKey == "" && len(tt.Columns) > 0 {
				g.TruthKey = tt.Columns[0]
			}
		}
	}
	return g, nil
}

func delimFor(p string) rune {
	if strings.HasSuffix(p, ".csv") {
		return ','
	}
	return '\t'
}
