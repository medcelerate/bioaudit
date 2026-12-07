# Tools with non-standard inputs and outputs

Real tools rarely take "a TSV" and write "a TSV". GATK wants a coordinate-sorted,
indexed BAM with read groups, a reference with `.fai` **and** `.dict`, and
Picard interval lists; STAR needs a genome *index directory* built from FASTA +
GTF, reads two FASTQs and writes `ReadsPerGene.out.tab`, `SJ.out.tab` and
`Log.final.out`. bioaudit handles this in four layers, all declared in
`tool.yaml`:

```
mock data / user data ──▶ transforms ──▶ prepare steps ──▶ tool command ──▶ convert ──▶ parse ──▶ derive ──▶ checks
 (generator files,          (metamorphic,   (adapters,        (your CLI)       (binary →   (formats,   (composite
  truth tables)              corruption)     commands, CWL)                     text)       gzip)       keys)
```

## 1. Inputs are files (or folders) with a name

An input's `format:` is a free-text label for humans; bioaudit never assumes
anything from it. The tool receives `{{.In.<name>}}` as an absolute path. A path
can be a directory (e.g. a STAR index).

## 2. Mock data that is coherent across files

Variant calling and alignment need inputs that agree with each other: reads
must align to the reference, the annotation must match the genome, and the
truth must match the reads. These generators produce such bundles:

| Generator | Files | Truth tables |
|---|---|---|
| `genome.variants` | `reference` (FASTA), `reads` (coordinate-sorted SAM, paired, read groups, correct CIGARs), `reads_1`/`reads_2` (the same pairs as FASTQ), `truth_vcf`, `intervals` (Picard interval_list), `targets` (BED) | main: planted variants keyed `CHROM:POS:REF:ALT` with `vtype`, `gt_class`; `reads` (true chrom/position, `duplicate` for planted PCR copies). Scalars include `duplicate_pairs`/`duplicate_reads` (Picard's definition) when `duplicate_fraction` > 0 |
| `rnaseq.transcriptome` | `reference` (FASTA), `annotation` (GTF), `reads_1`/`reads_2` (FASTQ), `transcriptome` (transcript FASTA), `alignments` (truth SAM: spliced CIGARs, flags, mate fields, `XS`) | main: `genes` (true read-pair counts); `transcripts` (true pairs per transcript; set `isoform_fraction` for exon-skipping isoforms); `junctions` (`chrom:start-end`, spanning reads); `reads` (true chrom/position of every read, keyed `name/1`) |
| `fastq.adapters` | `reads_1`/`reads_2` (FASTQ with TruSeq read-through) | main: every read keyed `name/1`, `name/2` with `insert`, `trimmed_length`, `has_adapter` |
| `chipseq.peaks` | `treatment`/`control` (BED6 reads), `chromsizes` | main: planted peaks keyed `chrom:start-end` with `reads`, `fold` |

The truth alignment SAM lets counting tools (featureCounts, htseq-count) be
audited independently of any aligner.

Indels in `genome.variants` are placed so their representation is unambiguous
(no left/right shifting), so any correct caller must report exactly the truth.
This was validated independently: `bcftools call` recovers 83/83 planted
variants with correct genotypes, and STAR's gene counts match the planted
counts (Pearson r = 1.0).

Checks pick a truth table with `truth_table: junctions`; `truth_table: none`
gives a check the output alone (e.g. an `expression` on a one-row log).

A generator writes extra files (e.g. `truth_vcf`) even if the tool does not
declare them as inputs; they are available to prepare steps.

Writing your own generator for an exotic format is a Go hook
(`sdk.RegisterGenerator`); see [adding-a-tool.md](adding-a-tool.md).

## 3. Prepare steps: from generated files to what the tool needs

`prepare:` is an ordered list of steps that run for every test and every
metamorphic variant, **after** transforms (so a shuffled SAM is re-sorted and
re-indexed, as in real life). Each step produces an input: it replaces an
existing one (`name: reads`) or adds a new one (`name: genome_index`). Exactly
one of `use`, `command` or `cwl`:

### Native adapters (`use:`)

```yaml
prepare:
  - {name: reference, use: fasta_index}   # copies the FASTA, writes .fai and .dict (with MD5s)
```

List them with `bioaudit adapters`. Add your own in Go with
`sdk.RegisterAdapter`.

### Commands (`command:`)

The command runs in the **tool's environment** (its setup folder, or inside its
Docker image), so it can use the tool's own utilities. `{{.Target}}` is where
the result must go: a fresh folder, or `folder/<produces>`.

```yaml
prepare:
  - name: reads
    produces: reads.bam
    command: "samtools sort -o {{.Target}} {{.In.reads}} && samtools index {{.Target}}"

  - name: genome_index          # a new input: a directory
    timeout: 20m
    command: >-
      {{.EnvDir}}/bin/STAR --runMode genomeGenerate --genomeDir {{.Target}}
      --genomeFastaFiles {{.In.reference}} --sjdbGTFfile {{.In.annotation}} ...
```

Building the index per version matters: STAR index formats change between
releases, and lineage then reflects the full pipeline of that version.

### CWL documents (`cwl:`)

If a preparation already exists as a CWL `CommandLineTool` or `Workflow`,
reference it instead of rewriting it:

```yaml
prepare:
  - name: reads
    cwl:
      file: cwl/sortsam.cwl                 # relative to the tool folder
      inputs: {reads: "{{.In.reads}}", java_options: "-Xmx1g"}
      outputs: {sorted: reads}              # CWL output id -> bioaudit input name
      runner: cwltool                       # default; or toil-cwl-runner, ...
      args: [--preserve-entire-environment, --quiet]
```

bioaudit **parses** the CWL document (YAML or JSON, packed `$graph` files,
map or list style `inputs`/`outputs`), and `bioaudit validate` checks that every
given input exists, every required input is set and every mapped output exists.
At run time it writes the job file (File/Directory values become CWL `File`
objects), runs the CWL runner on the host (the runner handles
`DockerRequirement` itself; the tool environment's `bin/` is put first on
`PATH`), reads the runner's output object and maps the produced files back to
inputs. `secondaryFiles` such as `.bai` or `.fai` arrive next to their primary
file. See `tools/gatk-haplotypecaller/cwl/sortsam.cwl`.

### Failures

A failing prepare step counts as the tool chain rejecting the input. A test
with `expect: {exit: nonzero}` (e.g. corrupted input) passes when preparation
already refuses it, and the report shows which step failed and its stderr.

## 4. Outputs

| Need | Spec |
|---|---|
| Tab-separated without header (STAR `SJ.out.tab`, `ReadsPerGene.out.tab`) | `format: tsv`, `no_header: true`, `columns: [...]` |
| Summary text (STAR `Log.final.out`, `samtools flagstat`) | `format: text` + `extract:` regexes → one row |
| VCF / VCF.gz | `format: vcf`: one row per ALT allele, plus `id` (`CHROM:POS:REF:ALT`), `vtype`, `gt`, `gt_class`; gVCF `<NON_REF>` alleles skipped |
| SAM | `format: sam`: plus `id` (`QNAME/1`, `/2`), `mapped`, `primary`, `NH` |
| Picard/GATK metrics | `format: picard_metrics` (the `## METRICS CLASS` table) |
| Anything gzipped/BGZF | decompressed automatically |
| Binary (BAM, CRAM, HDF5, ...) | `convert: {command: "samtools view {{.Path}} > {{.Target}}", format: sam}` (runs in the tool environment) |
| Composite keys | `derive: {id: "{chrom}:{start}-{end}"}` |
| Truly custom layouts | a Go hook: `sdk.RegisterFormat` (then `format: <name>`, options via `args:`) |

`bioaudit formats` lists them. Output digests for determinism and lineage are
computed on the **parsed** content (row order ignored), so a timestamp or
command line in a VCF header, or a multithreaded tool writing rows in a
different order, is not reported as a change.

## 5. Checks for these outputs

* `variant_concordance`: precision/recall per `variant_type` (snp/indel) and
  genotype concordance against the truth variants (or a user truth VCF).
* `set_concordance`: precision/recall/F1 of any reported key set (splice
  junctions, peaks, fusions) against a truth table.
* `close_to_truth`, `correlation`: counts vs truth.
* `expression` with `truth_table: reads`: per-read placement
  (`RNAME == truth.chrom and POS == truth.pos`, with `max_fraction`).
* `metamorphic` with `variant_column`: e.g. swapping mates must swap STAR's
  forward/reverse count columns.

## 6. Your own data

A dataset folder can hold any files: `reads.bam` (with `reads.bam.bai` next to
it), `reference.fa`, `annotation.gtf`, ... Prepare steps run on them too (inside
Docker, dataset folders are mounted read-only). A truth file may be a **VCF**
(e.g. a GIAB benchmark), which enables `variant_concordance` on real data:

```yaml
# tools/gatk-haplotypecaller/userdata/hg002-chr20/dataset.yaml
inputs: {reference: GRCh38_chr20.fa, reads: HG002.chr20.bam, intervals: chr20.interval_list}
truth: HG002_GRCh38_chr20_benchmark.vcf.gz
```
