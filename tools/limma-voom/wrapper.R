#!/usr/bin/env Rscript
# bioaudit wrapper for limma-voom: filterByExpr, TMM, voom, lmFit, eBayes
# (the limma/edgeR RNA-seq workflow). Filtered genes are written with NA.
suppressPackageStartupMessages({ library(limma); library(edgeR) })

args <- commandArgs(trailingOnly = TRUE)
opt <- function(flag, default = NULL) {
  i <- match(flag, args)
  if (is.na(i)) default else args[i + 1]
}
counts <- as.matrix(read.delim(opt("--counts"), row.names = 1, check.names = FALSE))
meta <- read.delim(opt("--metadata"), row.names = 1, check.names = FALSE)
missing <- setdiff(colnames(counts), rownames(meta))
if (length(missing) > 0) stop("samples missing from metadata: ", paste(head(missing), collapse = ", "))
meta <- meta[colnames(counts), , drop = FALSE]
lv <- sort(unique(as.character(meta$condition)))
if (length(lv) != 2) stop("expected two levels in condition")
group <- factor(meta$condition, levels = lv)

y <- DGEList(counts = counts, group = group)
keep <- filterByExpr(y)
y <- y[keep, , keep.lib.sizes = FALSE]
y <- calcNormFactors(y)
design <- model.matrix(~group)
v <- voom(y, design)
fit <- eBayes(lmFit(v, design))
tt <- topTable(fit, coef = 2, number = Inf, sort.by = "none")

out <- data.frame(gene = rownames(counts), log2FoldChange = NA_real_, AveExpr = NA_real_,
                  pvalue = NA_real_, padj = NA_real_, filtered = as.integer(!keep))
idx <- match(rownames(tt), out$gene)
out$log2FoldChange[idx] <- tt$logFC
out$AveExpr[idx] <- tt$AveExpr
out$pvalue[idx] <- tt$P.Value
out$padj[idx] <- tt$adj.P.Val
write.table(out, opt("--out"), sep = "\t", quote = FALSE, row.names = FALSE, na = "NA")
cat(sprintf("limma %s: %d genes, %d tested, %d at FDR < 0.05\n", packageVersion("limma"),
            nrow(out), sum(keep), sum(out$padj < 0.05, na.rm = TRUE)))
