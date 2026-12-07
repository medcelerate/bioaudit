# Verifying your own data

Mock data tells you whether a tool is *capable* of being right. Your data
tells you whether *your* results are affected. bioaudit runs the tool on your
dataset and applies checks that need no ground truth.

## Drop-in folder

```
tools/pydeseq2/userdata/
└── my-study/
    ├── counts.tsv        # file named after the tool input (any extension)
    ├── metadata.tsv
    └── dataset.yaml      # optional
```

```yaml
# dataset.yaml (all optional)
name: my-study
description: Liver RNA-seq, 8 vs 8
inputs: {counts: raw_counts.tsv, metadata: samples.tsv}   # if names differ
truth: validated_genes.tsv    # if you have known answers (qPCR-validated genes, spike-ins)
truth_key: gene
```

Every `bioaudit run pydeseq2` now also runs `userdata:my-study`.
Datasets are ignored by git (see `.gitignore`) unless you add them explicitly.

## Ad hoc

```bash
bioaudit verify pydeseq2 --data path/to/my-study
bioaudit verify pydeseq2 --input counts=raw.tsv --input metadata=samples.tsv --name liver
bioaudit verify pydeseq2 --data my-study --version 0.6.0 --version 0.7.0    # compare versions
```

## Which checks run

The `userdata:` section of the tool's `tool.yaml`. For PyDESeq2:

* `range` on adjusted p-values;
* `swing` between the MLE and shrunken LFC: significant genes whose shrunken
  estimate has the opposite sign (the Cook's/lfcShrink signature);
* `pydeseq2.flip_enrichment` using the tool's own `replaced` flag: are sign
  reversals concentrated in genes that had outliers replaced?
* `shrinkage-never-inflates`: |shrunk| must not exceed |MLE| by much;
* metamorphic variants (e.g. swapped group labels).

If you run several versions, `version_swing` checks compare your results row
by row between versions (sign flips of significant genes, extreme swings).

If a dataset provides `truth:`, truth-based checks in `userdata.checks`
(`sign_agreement`, `correlation`, ...) run too; otherwise they are skipped.

The `example-outliers` dataset in `tools/pydeseq2/userdata/` is mock data with
outliers, included so you can see what a positive result looks like.
