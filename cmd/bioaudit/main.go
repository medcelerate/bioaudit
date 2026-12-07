// Command bioaudit audits bioinformatics tools for silent bugs with static
// analysis, mock-data dynamic tests, statistical swing detection and version
// lineage, and writes a PDF report per tool run.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/medcelerate/bioaudit/internal/app"
	_ "github.com/medcelerate/bioaudit/internal/checks"
	"github.com/medcelerate/bioaudit/internal/lineage"
	_ "github.com/medcelerate/bioaudit/internal/mockdata"
	"github.com/medcelerate/bioaudit/internal/report"
	"github.com/medcelerate/bioaudit/internal/scaffold"
	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/internal/static"
	"github.com/medcelerate/bioaudit/pkg/sdk"
	_ "github.com/medcelerate/bioaudit/tools"
)

const usage = `bioaudit - find silent bugs in bioinformatics tools

Usage: bioaudit <command> [arguments] [flags]

Tools (one folder per tool under ./tools):
  list                         list tools and their versions
  new <name>                   create tools/<name>/ from a commented template
  validate [tool...]           check tool.yaml files for mistakes
  hooks                        regenerate tools/hooks_gen.go after adding Go hooks

Auditing:
  run <tool...> | --all        static + dynamic analysis, lineage and PDF report
  static <tool>                static analysis only
  verify <tool> --data DIR     check your own dataset (or --input name=path ...)
  lineage <tool>               version history and first-bad-version analysis
  report <result.json>         re-render a report from a saved result
  summary [--reports DIR]      cross-tool impact report (HTML/PDF) from the latest run of every tool version
  assert <tool> CHECK=STATUS   verify expected statuses in the latest reports (CI gate)

Building blocks:
  gen <generator> --out DIR    write a mock dataset (+ truth) to a folder
  generators | checks | transforms | adapters | formats | rules
                               list what is available
  doctor                       check the local setup (git, chrome, docker, ...)

Run 'bioaudit <command> -h' for the flags of a command.
`

type list []string

func (l *list) String() string { return strings.Join(*l, ",") }
func (l *list) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*l = append(*l, s)
		}
	}
	return nil
}

type common struct {
	tools, work, reports string
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.tools, "tools", envOr("BIOAUDIT_TOOLS", "tools"), "folder with one sub-folder per tool")
	fs.StringVar(&c.work, "work", envOr("BIOAUDIT_WORK", ".bioaudit"), "scratch folder for environments, caches and test runs")
	fs.StringVar(&c.reports, "reports", envOr("BIOAUDIT_REPORTS", "reports"), "where reports are written")
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// parse lets flags appear before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			os.Exit(2)
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	code := 0
	switch cmd {
	case "list", "ls":
		err = cmdList(args)
	case "new":
		err = cmdNew(args)
	case "validate":
		code, err = cmdValidate(args)
	case "hooks":
		err = cmdHooks(args)
	case "run":
		code, err = cmdRun(args, "")
	case "static":
		code, err = cmdRun(args, "static")
	case "verify":
		code, err = cmdVerify(args)
	case "lineage":
		err = cmdLineage(args)
	case "report":
		err = cmdReport(args)
	case "summary":
		err = cmdSummary(args)
	case "assert":
		code, err = cmdAssert(args)
	case "gen":
		err = cmdGen(args)
	case "generators":
		cmdGenerators()
	case "checks":
		cmdChecks()
	case "transforms":
		cmdTransforms()
	case "adapters":
		for _, a := range sdk.Adapters() {
			fmt.Printf("%s\n    %s\n", a.Name, a.Doc)
			printParams(a.Params)
			fmt.Println()
		}
		fmt.Println("Any command (prepare: [{name: x, command: ...}]) or CWL document (prepare: [{name: x, cwl: {file: ...}}]) can prepare inputs too.")
	case "formats":
		fmt.Println("Built-in output formats:")
		docs := map[string]string{"tsv": "tab-separated (no_header, columns, comment)", "csv": "comma-separated",
			"bed": "BED; adds id (chrom:start-end) and length", "vcf": "VCF/VCF.gz, one row per ALT; adds id, vtype, gt, gt_class",
			"sam": "SAM alignments; adds id (QNAME/1|/2), mapped, primary, NH", "text": "free text + extract: regexes -> one row",
			"json": "object or array of objects", "picard_metrics": "Picard/GATK metrics files (## METRICS CLASS table)"}
		for _, f := range spec.BuiltinFormats {
			fmt.Printf("  %-15s %s\n", f, docs[f])
		}
		if fs := sdk.Formats(); len(fs) > 0 {
			fmt.Println("Registered by tool hooks:")
			for _, f := range fs {
				fmt.Printf("  %-15s %s\n", f.Name, f.Doc)
			}
		}
		fmt.Println("Gzip/BGZF files are decompressed automatically; binary outputs (e.g. BAM) can use `convert:`.")
	case "rules":
		err = cmdRules(args)
	case "doctor":
		code = cmdDoctor(args)
	case "version", "--version", "-v":
		fmt.Println("bioaudit", app.Version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	var c common
	c.register(fs)
	parse(fs, args)
	tools, err := spec.LoadAll(c.tools)
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TOOL\tENV\tDEFAULT\tVERSIONS\tTESTS\tTITLE")
	for _, t := range tools {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n", t.Name, t.Environment.Kind, t.Versions.Default, strings.Join(t.Versions.Matrix, " "), len(t.Tests), t.Title)
	}
	w.Flush()
	return err
}

func cmdNew(args []string) error {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	var c common
	c.register(fs)
	lang := fs.String("language", "python", "main source language of the tool")
	hooks := fs.Bool("hooks", false, "also create hooks.go with an example custom Go check")
	pos := parse(fs, args)
	if len(pos) != 1 {
		return errors.New("usage: bioaudit new <name> [--language r] [--hooks]")
	}
	files, err := scaffold.NewTool(c.tools, pos[0], *lang, *hooks)
	if err != nil {
		return err
	}
	for _, f := range files {
		fmt.Println("created", f)
	}
	if *hooks {
		if _, _, err := scaffold.GenerateHooks(c.tools); err != nil {
			return err
		}
		fmt.Println("updated", filepath.Join(c.tools, "hooks_gen.go"), "- rebuild bioaudit (make build) to include the hooks")
	}
	fmt.Printf("\nNext: edit %s, then run: bioaudit validate %s\n", filepath.Join(c.tools, pos[0], "tool.yaml"), pos[0])
	return nil
}

func cmdValidate(args []string) (int, error) {
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	var c common
	c.register(fs)
	names := parse(fs, args)
	var tools []*spec.Tool
	var loadErr error
	if len(names) == 0 {
		tools, loadErr = spec.LoadAll(c.tools)
	} else {
		for _, n := range names {
			t, err := spec.Find(c.tools, n)
			if err != nil {
				loadErr = errors.Join(loadErr, err)
				continue
			}
			tools = append(tools, t)
		}
	}
	bad := 0
	if loadErr != nil {
		fmt.Println(loadErr)
		bad++
	}
	for _, t := range tools {
		errs := t.Validate()
		if len(errs) == 0 {
			fmt.Printf("✓ %s (%d tests, %d versions)\n", t.Name, len(t.Tests), len(t.Versions.Matrix))
			continue
		}
		bad++
		fmt.Printf("✗ %s\n", t.Name)
		for _, e := range errs {
			fmt.Printf("    %v\n", e)
		}
	}
	if _, err := static.LoadRules(); err != nil {
		fmt.Println("✗ built-in rules:", err)
		bad++
	}
	if bad > 0 {
		return 1, nil
	}
	return 0, nil
}

func cmdHooks(args []string) error {
	fs := flag.NewFlagSet("hooks", flag.ExitOnError)
	var c common
	c.register(fs)
	check := fs.Bool("check", false, "exit 1 if hooks_gen.go is out of date (for CI)")
	parse(fs, args)
	if *check {
		before, _ := os.ReadFile(filepath.Join(c.tools, "hooks_gen.go"))
		changed, _, err := scaffold.GenerateHooks(c.tools)
		if err != nil {
			return err
		}
		if changed {
			os.WriteFile(filepath.Join(c.tools, "hooks_gen.go"), before, 0o644)
			return errors.New("tools/hooks_gen.go is out of date: run `bioaudit hooks` and commit it")
		}
		fmt.Println("hooks_gen.go is up to date")
		return nil
	}
	changed, pkgs, err := scaffold.GenerateHooks(c.tools)
	if err != nil {
		return err
	}
	fmt.Printf("%d tool(s) with Go hooks: %s\n", len(pkgs), strings.Join(pkgs, ", "))
	if changed {
		fmt.Println("hooks_gen.go updated - rebuild bioaudit (make build)")
	}
	return nil
}

type runFlags struct {
	common
	versions    list
	all         bool
	allVersions bool
	tests       list
	data        list
	noPDF       bool
	noLineage   bool
	noUserData  bool
	strict      bool
	noFail      bool
	lineageDir  string
	jsonSummary string
	markdown    string
	only        string
	verbose     bool
}

func (f *runFlags) register(fs *flag.FlagSet) {
	f.common.register(fs)
	fs.Var(&f.versions, "version", "version(s) to run (repeatable or comma-separated)")
	fs.BoolVar(&f.allVersions, "all-versions", false, "run every version in versions.matrix (builds lineage)")
	fs.BoolVar(&f.all, "all", false, "run every tool")
	fs.Var(&f.tests, "test", "only run tests matching these names/globs")
	fs.Var(&f.data, "data", "extra user dataset folder(s)")
	fs.BoolVar(&f.noPDF, "no-pdf", false, "skip PDF generation (HTML only)")
	fs.BoolVar(&f.noLineage, "no-lineage", false, "do not record or compare lineage")
	fs.BoolVar(&f.noUserData, "no-userdata", false, "skip datasets in tools/<tool>/userdata")
	fs.BoolVar(&f.strict, "strict", false, "exit non-zero on WARN/XPASS too")
	fs.BoolVar(&f.noFail, "no-fail", false, "always exit 0 (report only)")
	fs.StringVar(&f.lineageDir, "lineage-dir", "", "store lineage here instead of tools/<tool>/lineage")
	fs.StringVar(&f.jsonSummary, "summary", "", "write a JSON summary of all runs to this file")
	fs.StringVar(&f.markdown, "markdown", "", "append a Markdown summary to this file (e.g. $GITHUB_STEP_SUMMARY)")
	fs.StringVar(&f.only, "only", "", "static or dynamic")
	fs.BoolVar(&f.verbose, "verbose", false, "print every tool command")
}

func (f *runFlags) options() app.Options {
	return app.Options{ToolsDir: f.tools, WorkDir: f.work, ReportsDir: f.reports, Versions: f.versions, AllVersions: f.allVersions,
		Only: f.only, Tests: f.tests, UserData: f.data, NoUserData: f.noUserData, NoPDF: f.noPDF, NoLineage: f.noLineage,
		LineageDir: f.lineageDir, CommandLine: "bioaudit " + strings.Join(os.Args[1:], " "), Verbose: f.verbose, Log: os.Stdout}
}

func cmdRun(args []string, only string) (int, error) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var f runFlags
	f.register(fs)
	names := parse(fs, args)
	if only != "" {
		f.only = only
	}
	if f.only != "" && f.only != "static" && f.only != "dynamic" {
		return 2, fmt.Errorf("--only must be static or dynamic")
	}
	var tools []*spec.Tool
	if f.all {
		ts, err := spec.LoadAll(f.tools)
		if err != nil {
			return 1, err
		}
		tools = ts
	} else {
		if len(names) == 0 {
			return 2, errors.New("name at least one tool, or use --all (see: bioaudit list)")
		}
		for _, n := range names {
			t, err := spec.Find(f.tools, n)
			if err != nil {
				return 1, err
			}
			tools = append(tools, t)
		}
	}
	return runTools(tools, f.options(), f)
}

func runTools(tools []*spec.Tool, opt app.Options, f runFlags) (int, error) {
	for _, t := range tools {
		if errs := t.Validate(); len(errs) > 0 {
			return 1, fmt.Errorf("%s is invalid:\n  %v", t.Name, errors.Join(errs...))
		}
	}
	var all []*report.Run
	for _, t := range tools {
		runs, err := app.RunTool(t, opt)
		if err != nil {
			return 1, err
		}
		all = append(all, runs...)
	}
	fmt.Println()
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TOOL\tVERSION\tVERDICT\tSUMMARY\tREPORT")
	worst := sdk.Pass
	for _, r := range all {
		rep := filepath.Join(r.Dir, "report.pdf")
		if _, err := os.Stat(rep); err != nil {
			rep = filepath.Join(r.Dir, "report.html")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Tool.Name, r.Version, r.Verdict, r.VerdictNote, rep)
		worst = sdk.Worst(worst, r.Verdict)
	}
	w.Flush()
	if f.jsonSummary != "" {
		type row struct {
			Tool, Version string
			Verdict       sdk.Status
			Note, Report  string
		}
		var rows []row
		for _, r := range all {
			rows = append(rows, row{r.Tool.Name, r.Version, r.Verdict, r.VerdictNote, r.Dir})
		}
		b, _ := json.MarshalIndent(rows, "", "  ")
		os.WriteFile(f.jsonSummary, b, 0o644)
	}
	if f.markdown != "" {
		if err := appendMarkdown(f.markdown, all); err != nil {
			fmt.Fprintln(os.Stderr, "markdown summary:", err)
		}
	}
	switch {
	case f.noFail:
		return 0, nil
	case worst == sdk.Fail || worst == sdk.Error:
		return 1, nil
	case f.strict && worst.Rank() >= sdk.Warn.Rank():
		return 1, nil
	}
	return 0, nil
}

type kv map[string]string

func (k kv) String() string { return fmt.Sprint(map[string]string(k)) }
func (k kv) Set(v string) error {
	i := strings.IndexByte(v, '=')
	if i <= 0 {
		return fmt.Errorf("expected name=value, got %q", v)
	}
	k[v[:i]] = v[i+1:]
	return nil
}

func cmdVerify(args []string) (int, error) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	var f runFlags
	f.register(fs)
	inputs := kv{}
	fs.Var(inputs, "input", "tool input as name=path (repeatable), instead of --data")
	truth := fs.String("truth", "", "optional truth table for --input mode")
	name := fs.String("name", "cli-dataset", "dataset name for --input mode")
	names := parse(fs, args)
	if len(names) != 1 {
		return 2, errors.New("usage: bioaudit verify <tool> --data DIR   or   --input counts=my.tsv --input metadata=samples.tsv")
	}
	t, err := spec.Find(f.tools, names[0])
	if err != nil {
		return 1, err
	}
	opt := f.options()
	opt.OnlyData = true
	opt.Only = "dynamic"
	if len(inputs) > 0 {
		cwd, _ := os.Getwd()
		ds := &spec.Dataset{Name: *name, Dir: cwd, Inputs: map[string]string{}, Truth: *truth}
		for k, v := range inputs {
			abs, _ := filepath.Abs(v)
			ds.Inputs[k] = abs
		}
		if ds.Truth != "" {
			ds.Truth, _ = filepath.Abs(ds.Truth)
		}
		opt.Datasets = append(opt.Datasets, ds)
	}
	if len(opt.UserData) == 0 && len(opt.Datasets) == 0 {
		fmt.Println("no --data/--input given: verifying datasets in", filepath.Join(t.Dir, t.UserData.Dir))
	}
	if len(t.UserData.Checks) == 0 {
		fmt.Println("note: tool.yaml has no userdata.checks; only execution and cross-version comparison will be checked")
	}
	return runTools([]*spec.Tool{t}, opt, f)
}

func cmdLineage(args []string) error {
	fs := flag.NewFlagSet("lineage", flag.ExitOnError)
	var c common
	c.register(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	ldir := fs.String("lineage-dir", "", "lineage store location (default tools/<tool>/lineage)")
	names := parse(fs, args)
	if len(names) != 1 {
		return errors.New("usage: bioaudit lineage <tool>")
	}
	t, err := spec.Find(c.tools, names[0])
	if err != nil {
		return err
	}
	opt := app.Options{LineageDir: *ldir}
	recs, err := opt.Lineage(t).Records()
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		fmt.Println("no lineage yet: run `bioaudit run", t.Name, "--all-versions`")
		return nil
	}
	a := lineage.Analyze(t.Name, recs)
	if *asJSON {
		b, _ := json.MarshalIndent(a, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	fmt.Printf("Lineage of %s (%d runs, %d versions)\n\n", t.Name, len(recs), len(a.Versions))
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "VERSION\tVERDICT\tSTATIC\tTESTS\tLAST RUN")
	for _, v := range a.Versions {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\n", v.Version, v.Verdict, v.Findings, v.Tests, v.Time.Format("2006-01-02 15:04"))
	}
	w.Flush()
	if len(a.Events) > 0 {
		fmt.Println("\nEvents:")
		for _, e := range a.Events {
			fmt.Println("  •", e)
		}
	}
	var hist []lineage.CheckHistory
	for _, h := range a.Checks {
		if h.Introduced != "" || h.Since != "" || h.Fixed != "" {
			hist = append(hist, h)
		}
	}
	if len(hist) > 0 {
		vers := make([]string, len(a.Versions))
		for i, v := range a.Versions {
			vers[i] = v.Version
		}
		fmt.Println("\nCheck history (P pass, W warn, F fail, x xfail, X xpass, E error, . not run):")
		w = tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintf(w, "CHECK\t%s\tNOTE\n", strings.Join(vers, "\t"))
		for _, h := range hist {
			var cells []string
			for _, v := range vers {
				cells = append(cells, map[sdk.Status]string{sdk.Pass: "P", sdk.Warn: "W", sdk.Fail: "F", sdk.XFail: "x", sdk.XPass: "X", sdk.Error: "E", sdk.Skip: "s"}[h.Statuses[v]])
				if cells[len(cells)-1] == "" {
					cells[len(cells)-1] = "."
				}
			}
			note := ""
			if h.Introduced != "" {
				note = "introduced in " + h.Introduced + " (last good " + h.LastGood + ")"
			} else if h.Since != "" {
				note = "present since " + h.Since
			}
			if h.Fixed != "" {
				note += " fixed in " + h.Fixed
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", h.Key, strings.Join(cells, "\t"), note)
		}
		w.Flush()
	}
	return nil
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	noPDF := fs.Bool("no-pdf", false, "HTML only")
	pos := parse(fs, args)
	if len(pos) != 1 {
		return errors.New("usage: bioaudit report <path/to/result.json>")
	}
	out, err := app.RenderReport(pos[0], *noPDF)
	if err != nil {
		return err
	}
	fmt.Println("wrote", out)
	return nil
}

func cmdSummary(args []string) error {
	fs := flag.NewFlagSet("summary", flag.ExitOnError)
	reports := fs.String("reports", "reports", "folder holding <tool>/<run>/result.json (e.g. downloaded CI artifacts)")
	out := fs.String("out", "", "output folder (default: <reports>/summary)")
	noPDF := fs.Bool("no-pdf", false, "HTML only")
	md := fs.String("markdown", "", "also append a Markdown summary to this file (e.g. $GITHUB_STEP_SUMMARY)")
	linkBase := fs.String("link-base", "", "URL under which the reports folder is published; --markdown then links every version to its report")
	readme := fs.String("readme", "", "also write the Markdown summary to this file, linking reports relative to it (e.g. <reports>/README.md)")
	parse(fs, args)
	if *out == "" {
		*out = filepath.Join(*reports, "summary")
	}
	s, err := report.BuildSummary(*reports)
	if err != nil {
		return err
	}
	if *md != "" {
		f, err := os.OpenFile(*md, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		f.WriteString(s.Markdown("", *linkBase))
		f.Close()
	}
	if *readme != "" {
		if err := os.WriteFile(*readme, []byte(s.Markdown(filepath.Dir(*readme), "")), 0o644); err != nil {
			return err
		}
	}
	p, err := report.WriteSummary(s, *out, *noPDF)
	if err != nil {
		return err
	}
	fmt.Printf("%d tools, %d versions, %d findings\nwrote %s\n", len(s.Tools), s.NumRuns, len(s.Findings), p)
	return nil
}

func cmdGen(args []string) error {
	fs := flag.NewFlagSet("gen", flag.ExitOnError)
	out := fs.String("out", "", "output folder (required)")
	seed := fs.Int("seed", 1, "random seed")
	set := kv{}
	fs.Var(set, "set", "generator parameter name=value (repeatable)")
	pos := parse(fs, args)
	if len(pos) != 1 || *out == "" {
		return errors.New("usage: bioaudit gen <generator> --out DIR [--set genes=500] [--seed 3]   (see: bioaudit generators)")
	}
	g, ok := sdk.LookupGenerator(pos[0])
	if !ok {
		return fmt.Errorf("unknown generator %q (see: bioaudit generators)", pos[0])
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	params := sdk.Args{}
	for k, v := range set {
		params[k] = v
		if strings.HasPrefix(v, "[") { // list syntax: levels=[ctrl,trt]
			var items []any
			for _, s := range strings.Split(strings.Trim(v, "[]"), ",") {
				items = append(items, strings.TrimSpace(s))
			}
			params[k] = items
		}
	}
	res, err := g.Fn(&sdk.GenContext{OutDir: *out, Params: params, Seed: uint64(*seed)})
	if err != nil {
		return err
	}
	for name, p := range res.Files {
		fmt.Printf("%-10s %s\n", name, p)
	}
	if res.Truth != nil {
		p := filepath.Join(*out, "truth.tsv")
		res.Truth.WriteTSV(p)
		fmt.Printf("%-10s %s\n", "truth", p)
	}
	b, _ := json.MarshalIndent(res.Scalars, "", "  ")
	p := filepath.Join(*out, "truth.json")
	os.WriteFile(p, b, 0o644)
	fmt.Printf("%-10s %s\n", "scalars", p)
	return nil
}

func printParams(ps []sdk.ParamDoc) {
	for _, p := range ps {
		def := ""
		if p.Default != "" {
			def = " (default " + p.Default + ")"
		}
		fmt.Printf("      %-22s %s%s\n", p.Name, p.Doc, def)
	}
}

func cmdGenerators() {
	for _, g := range sdk.Generators() {
		fmt.Printf("%s  → %s\n    %s\n", g.Name, strings.Join(g.Outputs, ", "), g.Doc)
		printParams(g.Params)
		fmt.Println()
	}
}

func cmdChecks() {
	for _, c := range sdk.Checks() {
		fmt.Printf("%s\n    %s\n", c.Name, c.Doc)
		printParams(c.Params)
		fmt.Println()
	}
	fmt.Println("version_swing (automatic)\n    Added for every keyed output when an older version's snapshot exists in lineage.")
}

func cmdTransforms() {
	for _, t := range sdk.Transforms() {
		fmt.Printf("%s\n    %s\n", t.Name, t.Doc)
		printParams(t.Params)
		fmt.Println()
	}
}

func cmdRules(args []string) error {
	fs := flag.NewFlagSet("rules", flag.ExitOnError)
	lang := fs.String("language", "", "only rules for this language")
	extra := list{}
	fs.Var(&extra, "dir", "extra rule folder(s)")
	parse(fs, args)
	rules, err := static.LoadRules(extra...)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSEVERITY\tSCOPE\tLANGUAGES\tTITLE")
	for _, r := range rules {
		if *lang != "" && len(r.Languages) > 0 && !strings.Contains(strings.Join(r.Languages, ","), *lang) {
			continue
		}
		langs := strings.Join(r.Languages, ",")
		if langs == "" {
			langs = "all"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Severity, r.Scope, langs, r.Title)
	}
	return w.Flush()
}

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	var c common
	c.register(fs)
	parse(fs, args)
	fmt.Println("bioaudit", app.Version)
	check := func(name, why string, required bool) bool {
		p, err := exec.LookPath(name)
		mark := "✓"
		if err != nil {
			mark = "·"
			if required {
				mark = "✗"
			}
			p = "not found"
		}
		fmt.Printf("  %s %-14s %-40s %s\n", mark, name, p, why)
		return err == nil || !required
	}
	ok := true
	ok = check("bash", "runs tool commands", true) && ok
	ok = check("git", "fetches source for static analysis", true) && ok
	if b := report.FindBrowser(); b != "" {
		fmt.Printf("  ✓ %-14s %-40s %s\n", "chrome", b, "prints PDF reports")
	} else {
		check("wkhtmltopdf", "prints PDF reports (no Chrome/Chromium found)", false)
	}
	check("docker", "environment.kind: docker", false)
	check("python3", "Python tools / wrappers", false)
	check("Rscript", "R tools / wrappers", false)
	tools, err := spec.LoadAll(c.tools)
	fmt.Printf("\n%d tool(s) in %s\n", len(tools), c.tools)
	if err != nil {
		fmt.Println("  ✗", err)
		ok = false
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	if len(names) > 0 {
		fmt.Println("  " + strings.Join(names, ", "))
	}
	if !ok {
		return 1
	}
	return 0
}

func appendMarkdown(path string, runs []*report.Run) error {
	var b strings.Builder
	b.WriteString("### bioaudit\n\n| Tool | Version | Verdict | Tests | Checks (pass/warn/fail/xfail) | Static |\n|---|---|---|---|---|---|\n")
	for _, r := range runs {
		var p, w, fl, x int
		for _, t := range r.Tests {
			for _, c := range t.Checks {
				switch c.Status {
				case sdk.Pass:
					p++
				case sdk.Warn, sdk.XPass:
					w++
				case sdk.Fail, sdk.Error:
					fl++
				case sdk.XFail:
					x++
				}
			}
		}
		st := "–"
		if r.Static != nil && r.Static.Result != nil {
			st = fmt.Sprintf("%d (%s)", len(r.Static.Result.Findings), r.Static.Verdict)
		}
		fmt.Fprintf(&b, "| %s | %s | **%s** | %d | %d / %d / %d / %d | %s |\n", r.Tool.Name, r.Version, r.Verdict, len(r.Tests), p, w, fl, x, st)
	}
	for _, r := range runs {
		var lines []string
		for _, t := range r.Tests {
			for _, c := range t.Checks {
				if c.Status == sdk.Fail || c.Status == sdk.Error || c.Status == sdk.XFail || c.Status == sdk.XPass {
					lines = append(lines, fmt.Sprintf("- `%s` %s **%s** %s — %s", r.Version, t.Name+"/"+c.ID, c.Status, c.Observed, c.Message))
				}
			}
		}
		if len(lines) > 0 {
			fmt.Fprintf(&b, "\n<details><summary>%s %s: %d notable checks</summary>\n\n%s\n</details>\n", r.Tool.Name, r.Version, len(lines), strings.Join(lines, "\n"))
		}
	}
	b.WriteString("\n")
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer fh.Close()
	_, err = fh.WriteString(b.String())
	return err
}

// cmdAssert checks expected statuses against the latest saved result of
// each version: bioaudit assert pydeseq2 --version 0.7.0 'spike-8v8/shrink-sign-vs-mle=XFAIL'
func cmdAssert(args []string) (int, error) {
	fs := flag.NewFlagSet("assert", flag.ExitOnError)
	var c common
	c.register(fs)
	var versions list
	fs.Var(&versions, "version", "only these versions (default: every version with a report)")
	pos := parse(fs, args)
	if len(pos) < 2 {
		return 2, errors.New("usage: bioaudit assert <tool> [--version V] 'test/check=STATUS[|STATUS]' ... ('verdict=WARN|PASS' checks the run verdict)")
	}
	tool, exps := pos[0], pos[1:]
	files, _ := filepath.Glob(filepath.Join(c.reports, tool, "*", "result.json"))
	latest := map[string]*report.Run{}
	for _, f := range files {
		r, err := report.Load(f)
		if err != nil {
			continue
		}
		if p, ok := latest[r.Version]; !ok || r.Started.After(p.Started) {
			latest[r.Version] = r
		}
	}
	if len(versions) == 0 {
		for v := range latest {
			versions = append(versions, v)
		}
	}
	lineage.SortVersions(versions)
	if len(versions) == 0 {
		return 1, fmt.Errorf("no reports for %s in %s", tool, c.reports)
	}
	bad := 0
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "VERSION\tCHECK\tEXPECTED\tACTUAL\t")
	for _, v := range versions {
		r, ok := latest[v]
		for _, e := range exps {
			i := strings.LastIndex(e, "=")
			if i <= 0 {
				return 2, fmt.Errorf("bad expectation %q (want test/check=STATUS)", e)
			}
			key, want := e[:i], strings.Split(strings.ToUpper(e[i+1:]), "|")
			actual := "missing"
			if ok {
				if key == "verdict" {
					actual = string(r.Verdict)
				}
				for _, t := range r.Tests {
					for _, ch := range t.Checks {
						if m, _ := filepath.Match(key, t.Name+"/"+ch.ID); m {
							actual = string(ch.Status)
						}
					}
				}
			}
			okk := false
			for _, wv := range want {
				if wv == actual {
					okk = true
				}
			}
			mark := "✓"
			if !okk {
				mark = "✗"
				bad++
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", v, key, strings.Join(want, "|"), actual, mark)
		}
	}
	w.Flush()
	if bad > 0 {
		return 1, fmt.Errorf("%d expectation(s) not met", bad)
	}
	return 0, nil
}
