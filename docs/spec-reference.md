# tool.yaml reference

Each audited tool lives in `tools/<name>/` with a `tool.yaml`. bioaudit parses
it strictly: unknown keys are errors with a line number and a "did you mean"
hint, so a typo never silently disables a test. Run `bioaudit validate` after
editing.

The YAML dialect is standard block/flow YAML **without** anchors, aliases, tags
or multiple documents. Two conveniences: scalars keep their exact text (so
`version: 1.10` stays `"1.10"`), and a value starting with `{{` is a plain
string (a template), not a flow map.

## Templates

Strings marked *template* use Go `text/template` syntax with these fields:

| Field | Meaning |
|---|---|
| `{{.Version}}` | version being audited |
| `{{.EnvDir}}` | cached environment folder of this version (`kind: setup` or `conda`) |
| `{{.ToolDir}}` | absolute path of `tools/<name>/` (wrapper scripts live here) |
| `{{.In.<input>}}` | absolute path of an input file |
| `{{.Out.<output>}}` | absolute path where an output must be written |
| `{{.OutDir}}`, `{{.InDir}}`, `{{.WorkDir}}` | test folders |
| `{{.Params.<name>}}` | generator parameter of the current test |
| `{{.Vars.<name>}}` | per-version variable (`versions.vars`) |
| `{{.SourceDir}}`, `{{.OutFile}}` | static analysis: source folder / SARIF output file |
| `{{.Target}}`, `{{.Path}}` | prepare/convert: where to write the result / the original output |
| `{{q .X}}` | shell-quote a value |
| `{{if hasSuffix .In.reads_1 ".gz"}}...{{end}}` | conditionals (`hasSuffix`, `hasPrefix`) |
| `{{param "strandedness" "reverse"}}` | a test parameter, or the default when the test does not set it |
| `{{pick (param "strandedness" "reverse") "reverse=2" "forward=1" "unstranded=0"}}` | map a value to a word, e.g. a parameter to a tool flag (an unknown value is an error) |

Missing fields are errors (`missingkey=error`).

## Top level

| Key | Type | Description |
|---|---|---|
| `name` | string | must equal the folder name; lowercase, digits, `.`, `_`, `-` |
| `title`, `description`, `homepage` | string | shown in reports |
| `language` | string | main source language (`python`, `r`, `c`, `cpp`, `go`, ...) |
| `tags`, `maintainers` | list | free text |
| `versions` | map | see below |
| `environment` | map | see below |
| `source` | map | where static analysis finds the code |
| `static` | map | static analysis options |
| `prepare` | list | input preparation steps (adapters, commands, CWL); see [custom-io.md](custom-io.md) |
| `command` | template | how to run the tool (bash) |
| `timeout` | duration | per execution, default `10m` |
| `inputs` | list | `{name, format, description}` |
| `outputs` | list | see below |
| `metrics` | list | numbers tracked across versions |
| `tests` | list | dynamic tests |
| `userdata` | map | checks for user datasets |
| `known_issues` | list | documented bugs (XFAIL/XPASS) |

### versions

```yaml
versions:
  default: "0.7.0"                 # used without --version
  matrix: ["0.4.12", "0.6.0", "0.7.0"]   # --all-versions, sorted oldest → newest
  vars:                            # per-version template variables
    "*":      {pins: ""}           # defaults for every version
    "0.4.12": {pins: "'anndata==0.10.9'"}
  detect:                          # for host/docker tools: read the real version
    command: samtools --version
    regex: 'samtools ([0-9.]+)'
```

Versions are ordered numerically (`0.4.12` > `0.4.9`, `1.10.0rc1` < `1.10.0`).

### environment

| Key | Description |
|---|---|
| `kind` | `host` (tool on PATH), `setup` (commands run once per version into `{{.EnvDir}}`, rebuilt when the commands change), `conda` (inferred when `packages` is set) or `docker` |
| `packages` | `kind: conda`: package specs installed from conda-forge + bioconda into `{{.EnvDir}}`, e.g. `["salmon={{.Version}}", "samtools=1.21"]`. bioaudit downloads [micromamba](https://github.com/mamba-org/micromamba-releases) once into `~/.cache/bioaudit` (or `$BIOAUDIT_CACHE`), and `{{.EnvDir}}/bin` is put first on `PATH` for every command, so commands call tools by name |
| `channels` | `kind: conda`: channels in priority order (default `conda-forge`, `bioconda`) |
| `setup` | list of templates. For `docker`, they run once inside `image` and the container is committed as `bioaudit/<tool>:<version>-<hash>`; for `conda`, they run after the packages are installed |
| `check` | template; readiness probe that must exit 0 |
| `image` | template; docker image for the version |
| `env` | extra environment variables for every command |

Every command also gets `BIOAUDIT_TOOL`, `BIOAUDIT_VERSION` and `BIOAUDIT_ENV_DIR`.

### source and static

```yaml
source:
  git: https://github.com/arq5x/bedtools2      # cloned once per ref into .bioaudit/cache
  ref: "v{{.Version}}"                         # template
  refs: {"1.50.*": RELEASE_3_22}               # explicit version → ref (glob keys)
  # path: "{{.EnvDir}}/lib/python3*/site-packages/pydeseq2"   # or analyze installed code
  include: ["src/**"]                          # globs relative to the source root
  sparse: [src]                                # sparse checkout for huge repositories
  exclude: ["src/utils/old/**"]
static:
  fail_on: high        # none (default) | low | medium | high | critical
  disable: [GEN-001]   # rule IDs to turn off
  rules: [my-rules]    # extra rule folders (tools/<tool>/rules is loaded automatically)
  languages: [r]       # restrict scanned languages
  external:            # any analyzer that writes SARIF (to {{.OutFile}} or stdout)
    - name: ruff
      command: ruff check --exit-zero --output-format sarif --output-file {{.OutFile}} {{.SourceDir}}
      optional: true   # skip when not installed
  disabled: false
```

By default, tests, docs, examples and vendored code are excluded.

### outputs

| Key | Description |
|---|---|
| `name` | output name used in checks and templates |
| `file` | file name in the output folder (default `<name>.<ext>`) |
| `stdout` | `true`: the tool's standard output is this output |
| `format` | `tsv` (default), `csv`, `bed` (adds `id` = `chrom:start-end` and `length`), `vcf`, `text`, `json` |
| `key` | row identifier column: joins with truth and with older versions |
| `no_header`, `columns`, `comment` | delimited-file parsing (`columns` renames, or names header-less files) |
| `extract` | for `text`: `column: regex` with one capture group → one-row table |
| `swing` | cross-version comparison: `columns`, `where`, `significant`, `z` (default 6), `min_effect`, `rel_tol`, `abs_tol`, `disabled` |
| `convert` | `{command, format}`: run on the raw output first (binary → text) |
| `derive` | new columns from templates, e.g. `id: "{chrom}:{start}-{end}"` |
| `args` | options for formats registered by Go hooks |

Formats: `tsv`, `csv`, `bed`, `vcf`, `sam`, `text`, `json`, `picard_metrics`, or one
registered with `sdk.RegisterFormat`. Gzip/BGZF is detected automatically.

### prepare

```yaml
prepare:
  - {name: reference, use: fasta_index}            # native adapter (bioaudit adapters)
  - name: reads                                    # command in the tool environment
    produces: reads.bam
    command: "samtools sort -o {{.Target}} {{.In.reads}} && samtools index {{.Target}}"
  - name: reads                                    # or a CWL document
    cwl:
      file: cwl/sortsam.cwl
      inputs: {reads: "{{.In.reads}}"}
      outputs: {sorted: reads}
      runner: cwltool
      args: [--quiet]
```

| Key | Description |
|---|---|
| `name` | input produced (replaces an existing input or adds one) |
| `use`, `from`, `args` | native adapter, the input it reads (default `name`), its options |
| `command`, `produces` | shell template; result at `{{.Target}}` (a folder, or folder/`produces`) |
| `cwl` | `file`, `inputs` (CWL input id → template/literal), `outputs` (CWL output id → input name), `runner`, `args` |
| `timeout` | per step |

### metrics

```yaml
metrics:
  - {name: n_significant, output: results, stat: count, where: "padj < 0.05"}
  - {name: median_lfc, output: results, column: log2FoldChange, stat: median_abs}
```

`stat`: `count`, `fraction`, `sum`, `mean`, `median`, `median_abs`, `sd`, `min`, `max`, `value` (first row).
Metrics appear in reports, are stored in lineage and are checked for unusual
jumps across versions. Checks can use them with `type: scalar, metric: <name>`.

### tests

| Key | Description |
|---|---|
| `name`, `description`, `tags` | |
| `generator` | mock data generator (`bioaudit generators`) |
| `params` | generator parameters |
| `seeds` | run once per seed (`name#seedN`); default `params.seed` or 1 |
| `data` | a fixed dataset folder instead of a generator |
| `map` | `tool_input: generator_output` when names differ |
| `transforms` | applied to inputs before running (e.g. corruption) |
| `variants` | `{name, transforms}`: extra runs on transformed inputs for `metamorphic` checks |
| `expect` | `{exit: zero|nonzero|any, on_unexpected: fail|warn}` |
| `deterministic` | run twice; outputs must be byte-identical |
| `checks` | list of checks (`bioaudit checks`) |
| `timeout` | override |

A check is `type:` plus its arguments, and optionally `id:` (shown in
reports and used by `known_issues`), `description:` and `on_fail: warn`.
Default ids are `<type>` or `<type>:<column>`.

Filters (`where:`, `significant:`, `called:`, `null:`, `assert:`) use a small
expression language: comparisons `< <= > >= == !=`, `and`/`or`/`not`,
`+ - * /`, `abs() log2() log10() log() sign() is_na() min() max() hasflag(x, bit)`, numbers,
quoted strings, and column names. Truth columns are prefixed `truth.`
(e.g. `truth.true_log2fc`). Comparisons with NA are false.

### userdata

```yaml
userdata:
  dir: userdata          # default
  checks: [...]          # oracle-free checks run on every dataset
  variants: [...]        # metamorphic variants for datasets
```

See [user-data.md](user-data.md).

### known_issues

```yaml
known_issues:
  - id: COOKS-LFCSHRINK
    title: lfc_shrink refits on raw counts ...
    url: https://zenodo.org/records/24589134
    checks: ["spike-8v8/shrink-sign-vs-mle", "spike-8v8/*-coverage-*"]   # test/check-id globs
    versions: []         # affected versions (empty = all)
```

A failing (or warning) check that matches becomes **XFAIL**: reported
prominently, but it does not fail the run. A matching check that passes becomes
**XPASS** (a warning that the issue may be fixed and the entry should be
updated).

## dataset.yaml (user data)

```yaml
name: my-study
description: Liver RNA-seq, 8 vs 8
inputs: {counts: raw_counts.tsv, metadata: samples.tsv}   # optional: default <input>.<ext>
truth: known_effects.tsv      # optional, enables truth-based checks (TSV/CSV, or a VCF keyed CHROM:POS:REF:ALT)
truth_key: gene
params: {}                    # available as {{.Params.x}}
```
