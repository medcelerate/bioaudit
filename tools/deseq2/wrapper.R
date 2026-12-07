#!/usr/bin/env Rscript
# bioaudit wrapper for DESeq2: standard workflow (DESeq + results + apeglm
# lfcShrink) writing MLE and shrunken log2 fold changes side by side.
# If this DESeq2 version supports lfcShrink(useReplaced=TRUE), the shrinkage
# refitted on the outlier-replaced counts is written as extra columns.
suppressPackageStartupMessages({
  library(DESeq2)
})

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
cond <- opt("--condition", "condition")
lv <- sort(unique(as.character(meta[[cond]])))
if (length(lv) != 2) stop("expected two levels in ", cond)
meta[[cond]] <- factor(meta[[cond]], levels = lv)

n_warn <- 0
warn_msgs <- character(0)
collect <- function(expr) withCallingHandlers(expr, warning = function(w) {
  n_warn <<- n_warn + 1
  warn_msgs <<- c(warn_msgs, conditionMessage(w))
  invokeRestart("muffleWarning")
})

# DESeqDataSetFromMatrix itself rejects non-integer and negative counts.
dds <- DESeqDataSetFromMatrix(countData = counts, colData = meta,
                              design = as.formula(paste0("~", cond)))
dds <- collect(DESeq(dds, quiet = TRUE))
coef <- resultsNames(dds)[2]
res <- results(dds, name = coef)
shr <- collect(lfcShrink(dds, coef = coef, type = "apeglm", quiet = TRUE))

lfc_rep <- rep(NA_real_, nrow(dds))
se_rep <- rep(NA_real_, nrow(dds))
if ("useReplaced" %in% names(formals(lfcShrink))) {
  s2 <- collect(lfcShrink(dds, coef = coef, type = "apeglm", useReplaced = TRUE, quiet = TRUE))
  lfc_rep <- s2$log2FoldChange
  se_rep <- s2$lfcSE
}
replaced <- if (!is.null(mcols(dds)$replace)) as.integer(mcols(dds)$replace %in% TRUE) else rep(0L, nrow(dds))

out <- data.frame(
  gene = rownames(res),
  baseMean = res$baseMean,
  log2FoldChange = res$log2FoldChange,
  lfcSE = res$lfcSE,
  stat = res$stat,
  pvalue = res$pvalue,
  padj = res$padj,
  log2FoldChange_shrunk = shr$log2FoldChange,
  lfcSE_shrunk = shr$lfcSE,
  log2FoldChange_shrunk_replaced = lfc_rep,
  lfcSE_shrunk_replaced = se_rep,
  replaced = replaced,
  check.names = FALSE
)
write.table(out, opt("--out"), sep = "\t", quote = FALSE, row.names = FALSE, na = "NA")
message(sprintf("DESeq2 %s: %d genes, %d replaced, %d warning(s)", packageVersion("DESeq2"),
                nrow(out), sum(replaced), n_warn))
for (m in unique(warn_msgs)) message("warning: ", substr(m, 1, 300))
