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

Other findings from the included audits (22 tools, every one across a version
matrix, all reproduced in CI; the CI run publishes them as one cross-tool PDF, see
[below](#cross-tool-impact-summary)):

| Tool | Finding | Versions | Impact |
|---|---|---|---|
| **fastp** | Paired FASTQs with different read counts (a truncated file, mates out of sync) only print `WARNNIG: different read numbers` and exit 0; reads are paired by position, so every pair after the first missing record is mismatched | **regression in 0.25.0** (0.23.4–0.24.3 stop with an error); 1.0.1, 1.4.0 affected, also 0.20.1 | silently corrupted pairs downstream (insert sizes, overlap trimming, alignment) |
| **featureCounts** | `-p` changed meaning in Subread 2.0.2: an unchanged command line now counts every read pair **twice** (20,000 → 40,000 on the same alignments) | 2.0.3 → 2.1.1 vs 2.0.1 | doubled counts in pipelines written for ≤ 2.0.1 |
| **htseq-count** | GTF and BAM with different contig names (`2` vs `chr2`): exit 0, no warning, every gene on that contig gets 0 (reads go to `__no_feature`) | 0.11.3 – 2.1.2 | genes silently missing; featureCounts matches `chr2`/`2` and counts correctly |
| **Salmon** | With `-l A`, libraries under ~50,000 fragments are quantified as **unstranded (IU)** with no message that detection did not happen (49,000 pairs → IU, 51,000 → ISR) | 1.5.2, 1.10.3; fixed in 2.x | strand information lost for small libraries |
| **edgeR** | QL pipeline calls null genes driven by a single sample's spike significant: FDR 21% (3.40) / 27% (4.x) on 8 vs 8; limma-voom on the same data: 4%, 0 outlier-driven calls | 3.40.0 – 4.4.0 | method limitation; check per-sample counts of top hits |
| **kallisto** | Exon-skipping isoform pairs off by 10–15% at 60,000 pairs (Salmon within 10%) | 0.46.2 – 0.51.1 | transcript-level, not gene-level |
| **STAR** | GTF contig mismatch: `genomeGenerate` exits 0, warning only in `Log.out`, every gene on that contig disappears from `ReadsPerGene.out.tab` | 2.7.9a – 2.7.11b | genes silently missing |
| **bcftools call** | Reads with contig names not in the reference: an error per position, but exit 0 with an empty VCF | 1.21 | empty call sets that look like "no variants" |
| **bwa mem / minimap2 / kallisto / Salmon 1.x / MACS3** | Truncated FASTQ, mates out of sync, or a control with mismatched contigs are accepted with exit 0 (bwa/minimap2 print a warning) | all audited | partial or mispaired results |

Everything else matches the planted truth in every audited version: STAR, HISAT2,
bwa mem and minimap2 read placement; featureCounts gene counts (exact); Salmon,
kallisto single-isoform counts; cutadapt and fastp trimmed lengths; samtools markdup
and Picard MarkDuplicates duplicate counts (exactly Picard's definition); freebayes,
bcftools and GATK SNP/indel recall and precision; MACS3 recovery of planted peaks;
limma-voom FDR. Two bioconda builds no longer run at all and are left out of the
matrices: **freebayes 1.3.8** (undefined vcflib symbol at startup) and **Salmon
1.9.0** (segfault in `salmon index`).

When YAML is not enough, write a check or generator in Go next to the spec. See
[docs/adding-a-tool.md](docs/adding-a-tool.md).

## Included tools

| Tool | Language | Environment | What is tested |
|---|---|---|---|
| [`pydeseq2`](tools/pydeseq2/tool.yaml) | Python | pip, 4 versions | truth recovery, FDR, calibration, coverage, Cook's/lfcShrink bug, metamorphic invariances, input validation, Excel gene names, custom Go check |
| [`deseq2`](tools/deseq2/tool.yaml) | R | Bioconductor Docker images per release (3.22, 3.24, devel) + GitHub devel | Cook's/lfcShrink bug with default and `useReplaced=TRUE`, truth recovery, FDR, calibration, input validation; tool-specific static rule |
| [`edger`](tools/edger/tool.yaml) | R | bioconda, 3 versions | QL F-test: FDR, power, calibration, fold changes vs truth, single-sample outliers, invariances |
| [`limma-voom`](tools/limma-voom/tool.yaml) | R | bioconda, 3 versions | same as edgeR |
| [`star`](tools/star/tool.yaml) | C++ | static binary per version (5 versions) | genome index built per version, gene counts / junctions / read placement vs truth, strandedness, mate-swap and read-order invariance, corrupted FASTQs, GTF contig mismatch |
| [`hisat2`](tools/hisat2/tool.yaml) | C++ | bioconda, 3 versions | index with annotated splice sites per version, read placement and spliced alignments vs truth, corrupted FASTQs |
| [`featurecounts`](tools/featurecounts/tool.yaml) | C | bioconda, 4 versions | exact gene counts on truth alignments (stranded, unstranded, isoforms), record order, contig names, the 2.0.2 `-p` change |
| [`htseq-count`](tools/htseq-count/tool.yaml) | Python | bioconda, 5 versions | exact gene counts on truth alignments, isoforms, contig names |
| [`salmon`](tools/salmon/tool.yaml) | C++/Rust | bioconda, 4 versions | transcript counts vs truth with exon-skipping isoforms, library-type detection, read-order stability, out-of-sync mates |
| [`kallisto`](tools/kallisto/tool.yaml) | C++ | bioconda, 4 versions | same as Salmon (strandedness given explicitly) |
| [`bwa-mem`](tools/bwa-mem/tool.yaml) | C | bioconda, 4 versions | read placement vs truth, one primary record per read, proper pairs, corrupted FASTQs |
| [`minimap2`](tools/minimap2/tool.yaml) | C | bioconda, 5 versions | same as bwa mem (`-x sr`) |
| [`cutadapt`](tools/cutadapt/tool.yaml) | Python | bioconda, 5 versions | trimmed length of every read vs its true insert, over-trimming, read order, corrupted FASTQs |
| [`fastp`](tools/fastp/tool.yaml) | C++ | bioconda, 6 versions | same as cutadapt (adapter found by PE overlap) |
| [`samtools-markdup`](tools/samtools-markdup/tool.yaml) | C | bioconda, 5 versions | flagged duplicates = planted + coincidental duplicates (Picard's definition), no read lost |
| [`picard-markduplicates`](tools/picard-markduplicates/tool.yaml) | Java | bioconda, 3 versions | same, plus the metrics file |
| [`gatk-haplotypecaller`](tools/gatk-haplotypecaller/tool.yaml) | Java | release zip per version (3 versions) | SNP/indel precision, recall and genotypes vs planted truth at 30x/10x, read-order invariance, missing read groups, contig mismatch; reads prepared by a **CWL** pre-processor |
| [`freebayes`](tools/freebayes/tool.yaml) | C++ | bioconda, 3 versions | same truth-based variant tests (calls normalised with `bcftools norm`) |
| [`bcftools-call`](tools/bcftools-call/tool.yaml) | C | host | same truth-based variant tests as GATK, reads prepared by a samtools command |
| [`macs3`](tools/macs3/tool.yaml) | Python | bioconda, 4 versions | recovery and precision of planted ChIP-seq peaks (overlap-based), read order, control contig mismatch |
| [`bedtools-merge`](tools/bedtools-merge/tool.yaml) | C++ | host | exact merged intervals vs truth, book-ended features, unsorted input rejection, determinism |
| [`samtools-flagstat`](tools/samtools-flagstat/tool.yaml) | C | host | every flagstat field vs truth, truncated input |

Most tools need only a `packages:` line: bioaudit installs each version from
bioconda into its own cached environment with
[micromamba](https://github.com/mamba-org/micromamba-releases), which it downloads
itself.

Tools with awkward I/O (index directories, BAM + index, `.dict` files, interval
lists, two-file paired reads, STAR's `SJ.out.tab`, bgzipped VCFs, Picard metrics,
binary outputs) are handled with **prepare steps** (native adapters, commands or
**CWL documents**), coherent multi-file generators and output converters; see
[docs/custom-io.md](docs/custom-io.md).

## How it works

```mermaid
flowchart LR
  spec[tools/&lt;tool&gt;/tool.yaml] --> env[Environment per version<br/>host · setup · conda · docker]
  env --> static[Static analysis<br/>rule pack + SARIF]
  env --> dyn[Dynamic tests]
  gen[Mock data + truth<br/>counts · genome+reads · RNA-seq · ChIP-seq · adapters] --> dyn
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
bioaudit summary [--reports DIR] [--out DIR] [--markdown FILE]    cross-tool impact report
bioaudit gen <generator> --out DIR [--set k=v] [--seed N]
bioaudit generators | checks | transforms | rules | doctor
```

Exit status: `1` if any run is FAIL/ERROR (XFAIL does not count), `0` otherwise;
`--strict` also fails on WARN/XPASS, `--no-fail` always exits 0.

## Cross-tool impact summary

`bioaudit summary` gathers the latest run of every tool version (locally, or the
report artifacts of a CI run) into one HTML/PDF: a tools × versions matrix, then
every check that did not pass with the scenario that triggers it, what was observed,
which versions are affected and the version where it was introduced. CI builds it in
the final job, uploads it as the **`bioaudit-summary`** artifact next to every
per-version PDF, and on `main` publishes everything to the
[**`audit-reports`** branch](https://github.com/medcelerate/bioaudit/tree/audit-reports)
(its README is the summary, linking each version's report).

## Project status

See [ROADMAP.md](ROADMAP.md) and the [milestones](https://github.com/medcelerate/bioaudit/milestones).
Contributions of new tools, generators and rules are welcome: a tool is one folder.

## License

MIT
