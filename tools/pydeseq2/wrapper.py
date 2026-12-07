#!/usr/bin/env python3
"""bioaudit wrapper for PyDESeq2.

Reads a genes x samples count matrix and a sample sheet, runs the standard
PyDESeq2 workflow (size factors, dispersions, Wald test, Cook's outlier
refitting) and writes one row per gene with both the MLE and the
apeGLM-shrunken log2 fold change, so bioaudit can compare them.

Works across PyDESeq2 versions: 0.4.x (design_factors=) and >= 0.5
(formulaic design=).
"""
import argparse
import inspect
import sys
import warnings

import numpy as np
import pandas as pd

warnings.simplefilter("ignore")  # keep stderr readable in reports

from pydeseq2.dds import DeseqDataSet  # noqa: E402
from pydeseq2.ds import DeseqStats  # noqa: E402

try:
    from pydeseq2 import __version__ as PYDESEQ2_VERSION
except ImportError:  # pragma: no cover
    PYDESEQ2_VERSION = "unknown"


def accepts(fn, name):
    return name in inspect.signature(fn).parameters


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--counts", required=True, help="genes x samples TSV (first column = gene id)")
    ap.add_argument("--metadata", required=True, help="sample sheet TSV (first column = sample id)")
    ap.add_argument("--out", required=True)
    ap.add_argument("--condition", default="condition")
    ap.add_argument("--ref", default=None, help="reference level (default: first level alphabetically)")
    ap.add_argument("--alt", default=None, help="tested level (default: the other level)")
    ap.add_argument("--no-refit-cooks", action="store_true")
    ap.add_argument("--min-replicates", type=int, default=7)
    a = ap.parse_args()

    counts = pd.read_csv(a.counts, sep="\t", index_col=0)
    counts.index = counts.index.astype(str)
    meta = pd.read_csv(a.metadata, sep="\t", index_col=0)
    meta.index = meta.index.astype(str)
    missing = [s for s in counts.columns if s not in meta.index]
    if missing:
        sys.exit(f"samples missing from metadata: {missing[:5]}")
    meta = meta.loc[counts.columns]
    counts = counts.T  # PyDESeq2 wants samples x genes

    if counts.isna().any().any():
        sys.exit("count matrix contains missing values")
    if (counts.values < 0).any():
        sys.exit("count matrix contains negative values")
    # Do NOT silently round: non-integer counts are an input error that the
    # tool itself is expected to catch (tested by bioaudit).

    cond = a.condition
    levels = sorted(meta[cond].astype(str).unique())
    if len(levels) != 2:
        sys.exit(f"expected exactly two levels in {cond}, found {levels}")
    ref = a.ref or levels[0]
    alt = a.alt or [lv for lv in levels if lv != ref][0]
    meta[cond] = pd.Categorical(meta[cond].astype(str), categories=[ref, alt])

    kw = dict(counts=counts, metadata=meta, refit_cooks=not a.no_refit_cooks)
    if accepts(DeseqDataSet.__init__, "design"):
        kw["design"] = f"~{cond}"
    else:  # PyDESeq2 0.4.x
        kw["design_factors"] = cond
        if accepts(DeseqDataSet.__init__, "ref_level"):
            kw["ref_level"] = [cond, ref]
    if accepts(DeseqDataSet.__init__, "min_replicates"):
        kw["min_replicates"] = a.min_replicates
    if accepts(DeseqDataSet.__init__, "quiet"):
        kw["quiet"] = True

    dds = DeseqDataSet(**kw)
    dds.deseq2()

    skw = dict(contrast=[cond, alt, ref])
    if accepts(DeseqStats.__init__, "quiet"):
        skw["quiet"] = True
    ds = DeseqStats(dds, **skw)
    ds.summary()
    mle = ds.results_df.copy()

    # Which genes were refit after Cook's outlier replacement: dds.var in
    # PyDESeq2 >= 0.5, dds.varm in 0.4.x.
    replaced = pd.Series(False, index=mle.index)
    for store in (dds.var, dds.varm):
        try:
            if "replaced" in store:
                flags = np.asarray(store["replaced"]).reshape(-1).astype(bool)
                replaced = pd.Series(flags, index=dds.var_names).reindex(mle.index).fillna(False).astype(bool)
                break
        except (KeyError, TypeError, ValueError):
            continue

    coeffs = [c for c in ds.LFC.columns if alt in str(c) and "intercept" not in str(c).lower()]
    if not coeffs:
        sys.exit(f"could not find LFC coefficient for {alt} in {list(ds.LFC.columns)}")
    ds.lfc_shrink(coeff=coeffs[0])
    shr = ds.results_df

    out = pd.DataFrame(
        {
            "gene": mle.index,
            "baseMean": mle["baseMean"].values,
            "log2FoldChange": mle["log2FoldChange"].values,
            "lfcSE": mle["lfcSE"].values,
            "stat": mle["stat"].values,
            "pvalue": mle["pvalue"].values,
            "padj": mle["padj"].values,
            "log2FoldChange_shrunk": shr["log2FoldChange"].reindex(mle.index).values,
            "lfcSE_shrunk": shr["lfcSE"].reindex(mle.index).values,
            "replaced": replaced.astype(int).values,
        }
    )
    out.to_csv(a.out, sep="\t", index=False, na_rep="NA", float_format="%.10g")
    print(f"pydeseq2 {PYDESEQ2_VERSION}: {len(out)} genes, {int(replaced.sum())} refit after Cook's replacement", file=sys.stderr)


if __name__ == "__main__":
    np.seterr(all="ignore")
    main()
