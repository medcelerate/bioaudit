# Adding a tool

A tool is one folder. This walkthrough adds a hypothetical R package
`fastde` that reads a count matrix and writes a results table.

## 1. Scaffold

```bash
bin/bioaudit new fastde --language r
```

```
tools/fastde/
├── tool.yaml            # commented template: edit this
├── README.md
└── userdata/README.md   # where users drop their own datasets
```

## 2. Say how to get each version

Pick the environment kind that matches how the tool is distributed:

```yaml
versions:
  default: "2.1.0"
  matrix: ["1.9.0", "2.0.0", "2.1.0"]

# a) on bioconda / conda-forge (most bioinformatics tools): the easiest way.
#    Each version gets its own environment, put on PATH for every command.
environment:
  packages: ["fastde={{.Version}}", "samtools=1.21"]

# b) already installed on the machine (apt, module load, ...)
environment: {kind: host}
versions: {detect: {command: "fastde --version", regex: 'fastde ([0-9.]+)'}}

# c) installed per version into a cached folder by your own commands
environment:
  kind: setup
  setup:
    - mkdir -p {{.EnvDir}}/lib
    - Rscript -e 'remotes::install_version("fastde", "{{.Version}}", lib = "{{.EnvDir}}/lib")'
  env: {R_LIBS_USER: "{{.EnvDir}}/lib"}     # (env values are not templated; use setup/command)

# d) one container image per version (biocontainers have most tools)
environment:
  kind: docker
  image: "quay.io/biocontainers/fastde:{{.Version}}--r43_0"
```

## 3. Wrap the command

If the tool's CLI does not directly produce a table, put a small wrapper script
in the folder and call it through `{{.ToolDir}}`:

```yaml
command: "Rscript {{.ToolDir}}/wrapper.R --counts {{.In.counts}} --meta {{.In.metadata}} --out {{.Out.results}}"
inputs:
  - {name: counts, format: counts-matrix}
  - {name: metadata, format: sample-sheet}
outputs:
  - name: results
    file: results.tsv
    key: gene
    swing: {significant: "padj < 0.05"}
```

Output tips:

* give every row-level output a `key` so it can be joined with the truth and
  with older versions;
* expose *both* sides of any internal comparison you care about (e.g. raw and
  shrunken estimates, before/after filtering) as columns: that is what lets
  `swing` and `sign_agreement` catch inconsistencies like the lfcShrink bug;
* for text reports, use `format: text` with `extract` regexes.

## 4. Choose mock data and checks

```bash
bin/bioaudit generators       # what mock data exists, with parameters
bin/bioaudit checks           # every check and its arguments
bin/bioaudit gen counts.negbinom --out /tmp/x --set genes=200   # look at the data
```

Design tests around **scenarios** that stress the method:

* a clean baseline (truth recovery, calibration, determinism),
* the edge cases the method is supposed to handle (outliers, zeros, few
  replicates, unbalanced groups, book-ended intervals, ...),
* a *control* scenario that isolates the mechanism (e.g. the same outliers with
  too few replicates to trigger outlier replacement),
* metamorphic variants (row/sample order, label swaps, scaling, renamed IDs),
* negative tests with corrupted input and `expect: {exit: nonzero}`.

## 5. Static analysis source

```yaml
source:
  git: https://github.com/me/fastde
  ref: "v{{.Version}}"
  include: ["R/**", "src/**"]
static:
  fail_on: none
```

Add tool-specific rules in `tools/fastde/rules/*.yaml` (see
[static-analysis.md](static-analysis.md)); they are loaded automatically.

## 6. Custom Go hooks (optional)

When a check needs logic YAML cannot express, write it in Go in the tool
folder. `bioaudit new fastde --hooks` creates a commented `hooks.go`:

```go
package fastde

import "github.com/medcelerate/bioaudit/pkg/sdk"

func init() {
    sdk.RegisterCheck("fastde.monotone_dose", "Effect grows with dose",
        func(ctx *sdk.CheckContext, args sdk.Args) sdk.CheckResult {
            out, err := ctx.WithTruth(args.String("output", "results"))   // output + truth.* columns
            if err != nil {
                return sdk.Errorf("%v", err)
            }
            // ... compute ...
            res := sdk.Passf("effects increase with dose")
            res.AddStat("spearman", 0.97)
            return res
        })
}
```

Then `bin/bioaudit hooks && make build` (CI checks `hooks --check`).
You can also register generators (`sdk.RegisterGenerator`) and transforms
(`sdk.RegisterTransform`). The `pkg/sdk` API gives you tables, the filter
language, typed arguments and plots; `pkg/stats` gives robust statistics and
seeded random distributions (negative binomial, gamma, Poisson, ...).
See [`tools/pydeseq2/hooks.go`](../tools/pydeseq2/hooks.go) for a complete
example (a Fisher exact test that checks *where* sign reversals happen).

## 7. Run, read, record

```bash
bin/bioaudit validate fastde
bin/bioaudit run fastde                 # default version
bin/bioaudit run fastde --all-versions  # builds lineage
bin/bioaudit lineage fastde
```

Commit `tools/fastde/lineage/runs.jsonl` to keep the history with the tool.
When you confirm a bug, document it under `known_issues` so the suite stays
green while the problem is tracked, and you are told when it gets fixed.
