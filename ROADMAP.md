# Roadmap

Milestones are tracked on GitHub: https://github.com/medcelerate/bioaudit/milestones

| # | Milestone | Scope | Status |
|---|---|---|---|
| M0 | Scaffold & CI | Go module with zero dependencies, CLI, GitHub Actions (build, vet, race tests, validation) | ✅ v0.1.0 |
| M1 | Tool spec & SDK | `tool.yaml` with a strict parser (line numbers, typo hints), one folder per tool, Go SDK for checks/generators/transforms, `bioaudit new`, hook registry | ✅ v0.1.0 |
| M2 | Static analysis | Line/function/file-scoped rules for Python, R, C/C++, Go; provenance, numeric, language and genomics rule packs; per-version source (git/installed); suppressions; SARIF in/out; external analyzers | ✅ v0.1.0 |
| M3 | Mock data | NB counts with planted DE, outlier spikes, zero inflation, ID traps; BED, SAM, FASTQ, FASTA, VCF with exact truth; 10 transforms (metamorphic + corruption) | ✅ v0.1.0 |
| M4 | Dynamic runner & checks | host/setup/docker environments (cached per version), timeouts, peak memory, determinism, metamorphic variants, negative tests, known issues (XFAIL/XPASS) | ✅ v0.1.0 |
| M5 | Statistics & swings | robust z, KS, Wilson, binomial, BH; truth, calibration, FDR, coverage checks; within-run and cross-version swing detection | ✅ v0.1.0 |
| M6 | Lineage | run history per tool, first-bad-version for checks, static findings, metric swings, output changes; partial-run merging | ✅ v0.1.0 |
| M7 | Reports | self-contained HTML with SVG charts → PDF (Chrome/Chromium, wkhtmltopdf fallback) | ✅ v0.1.0 |
| M8 | User data | drop-in datasets, `bioaudit verify`, oracle-free checks, cross-version comparison | ✅ v0.1.0 |
| M9 | Example tools & docs | pydeseq2, deseq2 (Docker), bedtools merge, samtools flagstat; docs | ✅ v0.1.0 |
| M10 | CI green & release | all jobs green, reports as artifacts, v0.1.0 tag | ✅ v0.1.0 |

| M11 | Non-standard I/O | prepare steps (native adapters, commands, CWL documents), coherent genome/RNA-seq generators with multiple truth tables, VCF/SAM/Picard/gzip/convert/derive outputs, variant & set concordance; STAR, GATK HaplotypeCaller, bcftools call audits | ✅ |

| M12 | Tool coverage & impact summary | `environment.kind: conda` (bioconda per version via micromamba); generators for PCR duplicates, isoforms/transcriptome/truth alignments, adapter read-through, ChIP-seq peaks; `fastq` format, `interval_overlap` check, `hasflag()`; 15 new tools (featureCounts, htseq-count, Salmon, kallisto, bwa mem, minimap2, HISAT2, cutadapt, fastp, samtools markdup, Picard MarkDuplicates, freebayes, MACS3, edgeR, limma-voom) across version matrices in CI; `bioaudit summary` cross-tool HTML/PDF built by CI | ✅ |

## Next

* **CWL beyond preprocessing**: run whole tools defined in CWL (`command:` replaced by a CWL document), import test inputs from CWL job files.
* **More tools**: scanpy/Seurat normalization and clustering, Bismark/methylation
  callers, somatic callers (Mutect2, Strelka) vs planted tumour/normal truth,
  structural-variant callers, DESeq2/edgeR/limma on multi-factor designs.
* **Generators**: single-cell count matrices (zero inflation, ambient RNA),
  multi-factor designs and batch effects, bisulfite reads, somatic mixtures,
  long reads.
* **Static analysis**: tree-sitter based data-flow rules (track which
  variable a model is fitted on), automatic rule suggestions from a fixed bug's
  diff, R/Python "same function, different data source" detection across files.
* **Dynamic analysis**: property-based fuzzing of generator parameters
  (shrink to a minimal failing dataset), automatic bisection over a version
  range, parallel test execution.
* **Lineage**: a static HTML dashboard over all tools, publishing to GitHub
  Pages, a cross-tool "known bugs" registry.
* **Literature exposure**: link known issues to citing papers (as in the
  lfcShrink preprint) to estimate impact.
