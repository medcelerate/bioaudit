# bioaudit

**Find silent bugs in bioinformatics tools before they reach a paper.**

[![CI](https://github.com/medcelerate/bioaudit/actions/workflows/ci.yml/badge.svg)](https://github.com/medcelerate/bioaudit/actions/workflows/ci.yml)

In November 2026 a preprint showed that `DESeq2::lfcShrink()` has, since 2017,
fitted its shrinkage on the *original* counts while the dispersions and Wald
p-values come from the *Cook's-outlier-replaced* counts
([Zenodo 10.5281/zenodo.24589134](https://zenodo.org/records/24589134)). The result:
significant genes whose shrunken fold change has the opposite sign, near-zero
interval coverage under single-sample outliers, and altered figures in published
studies. Nothing crashed. Nothing warned. The numbers just looked plausible.

bioaudit is a framework for hunting that class of bug systematically, in any
tool, in any language:

| | What it does |
|---|---|
| **Static analysis** | Scans the tool's source (per version) with a bioinformatics-aware rule pack: data-provenance mismatches like the lfcShrink bug, numeric/statistical pitfalls, coordinate conventions, silent error handling. Imports any SARIF analyzer (ruff, semgrep, CodeQL...). |
| **Dynamic analysis** | Runs the real tool on mock datasets with **planted ground truth** (negative-binomial counts with known fold changes and outlier spikes; coherent genome + reads + truth VCF; spliced RNA-seq with GTF and known counts/junctions; BED, SAM, FASTQ, FASTA, VCF) and checks the output statistically: sign agreement, FDR, p-value calibration, interval coverage, variant/junction concordance, exact truth. |
| **Any I/O** | Prepare steps turn generated files into what a tool needs (sorted/indexed BAM, `.fai`/`.dict`, genome index directories), natively, via commands, or via **CWL documents**; outputs can be converted, decompressed and parsed from VCF, SAM, Picard metrics, STAR tables, or custom formats. |
| **Metamorphic & negative tests** | No ground truth needed: shuffling genes/samples must not change results, swapping group labels must negate fold changes, corrupted input must be rejected loudly. |
| **Swing detection** | Robust z-scores, sign-flip counts and KS tests flag *wild swings* between two estimates (e.g. MLE vs shrunken LFC) and between tool versions on the same data. |
| **Version lineage** | Every run is recorded per tool version; bioaudit tells you the **first version where a check started failing**, when a static finding appeared, and which metrics jumped. |
| **Your data** | Drop a dataset in `tools/<tool>/userdata/<name>/` (or `bioaudit verify <tool> --data DIR`) and it is checked with the oracle-free checks and compared across versions. |
| **Reports** | One self-contained HTML report per tool run with SVG charts, printed to **PDF** via headless Chrome. |

Everything is defined **per tool, in one folder**, with a declarative `tool.yaml`.
Custom logic, when needed, is a few lines of Go registered from that folder.
bioaudit itself is a single Go binary with **zero third-party dependencies**.

## What it finds today

Out of the box, against **PyDESeq2 0.7.0** (the current release, mock data, 8 vs 8 samples, 150 genes with a single-sample outlier):

```
static   BIO-PROV-001  ds.py:427 lfc_shrink   counts=self.dds.X[:, self.dds.non_zero_idx]
         → refit on raw counts in a module that also uses outlier-replaced counts

dynamic  spike-8v8
  PASS   mle-sign-vs-truth                 0 sign flips of 190
  XFAIL  shrink-sign-vs-mle                10 significant genes change sign after shrinkage
  XFAIL  shrunk-sign-vs-truth              10 sign flips of 190 (5.26%, 95% CI 2.9–9.4%)
  XFAIL  shrunk-ci-coverage-outlier-genes  coverage 0.00% (95% CI 0–12.5%, n=27)   ← the paper's "0% coverage"
  XFAIL  flips-enriched-in-outlier-genes   10/27 outlier genes vs 0/169 clean genes (Fisher p = 4.6e-10)
  XFAIL  shrinkage-never-inflates          non-significant genes inflated from ~0 to |LFC| > 3
  spike-4v4-control (no Cook's refit)      0 sign flips  → the failure is specific to the refit path
```

Against **DESeq2 itself** (official Bioconductor Docker images, verified in CI):

| DESeq2 | default `lfcShrink` (apeglm) | `useReplaced=TRUE` | static analysis |
|---|---|---|---|
| 1.50 (Bioconductor 3.22, version used in the paper) | significant genes reverse sign | option does not exist | **BIO-PROV-002** flags `lfcShrink`: `Y <- counts(dds)` |
| Bioconductor devel (Dec 2026) | significant genes reverse sign | option does not exist yet | **BIO-PROV-002** flags `lfcShrink` |
| 1.55.3 (GitHub devel, upstream mitigation) | significant genes reverse sign | **no reversals** ✓ | **DESEQ2-001**: the fix is opt-in (`useReplaced = FALSE` default) |

Across the PyDESeq2 version matrix (`bioaudit run pydeseq2 --all-versions && bioaudit lineage pydeseq2`):

```
CHECK                                         0.4.12  0.5.4  0.6.0  0.7.0  NOTE
spike-8v8/shrink-sign-vs-mle                  x       x      x      x      present since 0.4.12
spike-8v8/shrunk-ci-coverage-outlier-genes    x       x      x      x      present since 0.4.12
spike-4v4-control/shrinkage-never-inflates    x       P      P      P      present since 0.4.12, fixed in 0.5.4
```

Two side findings came out of the same run: **PyDESeq2 0.4.12 no longer runs with
today's anndata/pandas** (it has no upper bounds; the audit pins the old stack via
`versions.vars`), and **0.4.x shrinkage can inflate an outlier-driven estimate even
without Cook's refitting** (MLE 0.21 → shrunk 1.31), which is gone from 0.5.4 on.
XFAIL means "matches a documented known issue". The run stays green, and if a bug
is fixed the check turns into XPASS and tells you to update the entry.

Other findings from the included audits:

* **STAR (2.7.9a → 2.7.11b)**: gene counts, splice junctions (68/68) and read placement match
  the simulation in every version, but if the GTF's contig names don't match the genome
  (`2` vs `chr2`), `genomeGenerate` exits 0, writes a warning only to `Log.out`, and **silently
  drops every gene on that contig** from `ReadsPerGene.out.tab`.
* **bcftools call**: with reads whose contig names don't match the reference, it logs an
  error per position but **exits 0 with an empty VCF**.
* **GATK HaplotypeCaller**: 100% SNP/indel precision and recall at 30x, correct genotypes,
  and it refuses reads without read groups or with mismatched contigs.

## Quick start

```bash
git clone https://github.com/medcelerate/bioaudit && cd bioaudit
make build                      # → bin/bioaudit  (Go ≥ 1.24, no other dependencies)
bin/bioaudit doctor             # checks git, Chrome (for PDF), docker, python3, Rscript

bin/bioaudit list
bin/bioaudit run pydeseq2                    # default version: static + dynamic + PDF report
bin/bioaudit run pydeseq2 --all-versions     # whole version matrix → lineage
bin/bioaudit lineage pydeseq2                # first-bad-version analysis
bin/bioaudit verify pydeseq2 --data my-study/   # check your own dataset
```

Reports land in `reports/<tool>/<run-id>/` (`report.pdf`, `report.html`,
`result.json`, `static.sarif`); every test keeps its inputs, truth, outputs,
stdout/stderr and an exact `command-*.sh` in `.bioaudit/runs/<run-id>/`.

## Adding a tool

```bash
bin/bioaudit new mytool --language r      # creates tools/mytool/ with a commented tool.yaml
$EDITOR tools/mytool/tool.yaml
bin/bioaudit validate mytool              # catches typos with line numbers ("did you mean ...?")
bin/bioaudit run mytool
```

A minimal `tool.yaml`:

```yaml
name: mytool
versions: {default: "1.2.0", matrix: ["1.0.0", "1.1.0", "1.2.0"]}
environment:                       # how to get a given version (cached per version)
  kind: setup
  setup:
    - python3 -m venv {{.EnvDir}}
    - "{{.EnvDir}}/bin/pip install mytool=={{.Version}}"
source: {git: https://github.com/me/mytool, ref: "v{{.Version}}"}   # for static analysis
command: "{{.EnvDir}}/bin/mytool --in {{.In.counts}} --out {{.Out.results}}"
inputs:  [{name: counts}]
outputs: [{name: results, file: results.tsv, key: gene}]
tests:
  - name: basic
    generator: counts.negbinom
    params: {genes: 2000, samples_per_group: 4, de_fraction: 0.1}
    checks:
      - {type: correlation, output: results, column: log2FC, truth: true_log2fc, min: 0.8}
      - {type: sign_agreement, output: results, column: log2FC, truth: true_log2fc, where: "padj < 0.05", max_rate: 0.01}
      - {type: pvalue_calibration, output: results, column: pvalue}
```

Environments can be `host` (already installed; version auto-detected), `setup`
(commands run once per version into a cached folder: pip, conda, R, cargo...),
or `docker` (one image per version, optionally with cached setup layers).
When YAML is not enough, write a check or generator in Go next to the spec. See
[docs/adding-a-tool.md](docs/adding-a-tool.md).

## Included tools

| Tool | Language | Environment | What is tested |
|---|---|---|---|
| [`pydeseq2`](tools/pydeseq2/tool.yaml) | Python | pip, 4 versions | truth recovery, FDR, calibration, coverage, Cook's/lfcShrink bug, metamorphic invariances, input validation, Excel gene names, custom Go check |
| [`deseq2`](tools/deseq2/tool.yaml) | R | Bioconductor Docker images per release (3.22, 3.24, devel) + GitHub devel | Cook's/lfcShrink bug with default and `useReplaced=TRUE`, truth recovery, FDR, calibration, input validation; tool-specific static rule |
| [`star`](tools/star/tool.yaml) | C++ | static binary per version (5 versions) | genome index built per version, gene counts / junctions / read placement vs truth, strandedness, mate-swap and read-order invariance, corrupted FASTQs, GTF contig mismatch |
| [`gatk-haplotypecaller`](tools/gatk-haplotypecaller/tool.yaml) | Java | release zip per version (3 versions) | SNP/indel precision, recall and genotypes vs planted truth at 30x/10x, read-order invariance, missing read groups, contig mismatch; reads prepared by a **CWL** pre-processor |
| [`bcftools-call`](tools/bcftools-call/tool.yaml) | C | host | same truth-based variant tests as GATK, reads prepared by a samtools command |
| [`bedtools-merge`](tools/bedtools-merge/tool.yaml) | C++ | host | exact merged intervals vs truth, book-ended features, unsorted input rejection, determinism |
| [`samtools-flagstat`](tools/samtools-flagstat/tool.yaml) | C | host | every flagstat field vs truth, truncated input |

Tools with awkward I/O (index directories, BAM + index, `.dict` files, interval
lists, two-file paired reads, STAR's `SJ.out.tab`, bgzipped VCFs, Picard metrics,
binary outputs) are handled with **prepare steps** (native adapters, commands or
**CWL documents**), coherent multi-file generators and output converters; see
[docs/custom-io.md](docs/custom-io.md).

## How it works

```mermaid
flowchart LR
  spec[tools/&lt;tool&gt;/tool.yaml] --> env[Environment per version<br/>host · setup · docker]
  env --> static[Static analysis<br/>rule pack + SARIF]
  env --> dyn[Dynamic tests]
  gen[Mock data + truth<br/>counts · BED · SAM · FASTQ · VCF] --> dyn
  user[userdata/&lt;dataset&gt;] --> dyn
  dyn --> checks[Checks & statistics<br/>truth · metamorphic · swing]
  static --> verdict
  checks --> verdict[Verdict<br/>known issues → XFAIL/XPASS]
  verdict --> lineage[(Lineage<br/>runs.jsonl + snapshots)]
  lineage -->|baseline of previous version| checks
  verdict --> report[HTML → PDF report]
  lineage --> report
```

* **Statistics** – see [docs/statistics.md](docs/statistics.md): every check states what it
  measured (with confidence intervals where it matters) and the decision rule.
* **Static rules** – [docs/static-analysis.md](docs/static-analysis.md): line-, function- and
  file-scoped regex rules with "must contain / must not contain" logic, suppressions
  (`# bioaudit:ignore[RULE]`) and per-tool rule packs.
* **Lineage** – [docs/lineage.md](docs/lineage.md).
* **Your data** – [docs/user-data.md](docs/user-data.md).
* **Non-standard inputs/outputs, CWL pre-processors** – [docs/custom-io.md](docs/custom-io.md).
* **Spec reference** – [docs/spec-reference.md](docs/spec-reference.md).

## CLI

```
bioaudit list | new | validate | hooks
bioaudit run <tool...>|--all [--version V]... [--all-versions] [--test NAME] [--only static|dynamic]
                             [--data DIR] [--no-pdf] [--no-lineage] [--strict] [--no-fail] [--summary FILE]
bioaudit static <tool>       bioaudit verify <tool> --data DIR | --input name=path ...
bioaudit lineage <tool>      bioaudit report <result.json>
bioaudit gen <generator> --out DIR [--set k=v] [--seed N]
bioaudit generators | checks | transforms | rules | doctor
```

Exit status: `1` if any run is FAIL/ERROR (XFAIL does not count), `0` otherwise;
`--strict` also fails on WARN/XPASS, `--no-fail` always exits 0.

## Project status

See [ROADMAP.md](ROADMAP.md) and the [milestones](https://github.com/medcelerate/bioaudit/milestones).
Contributions of new tools, generators and rules are welcome: a tool is one folder.

## License

MIT
