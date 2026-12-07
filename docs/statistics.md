# Statistics behind the checks

Every check reports what it measured (the *observed* value, with a confidence
interval where the sample size matters), the *expected* value, and applies an
explicit decision rule. Implementations are in `internal/checks` and
`pkg/stats` (pure Go, seeded and reproducible).

## Ground-truth checks (mock data)

| Check | Measures | Default decision |
|---|---|---|
| `close_to_truth` | per row `|est − truth| ≤ abs_tol + rel_tol·|truth|`; RMSE, MAE, bias | FAIL if the fraction outside > `max_fraction_outside` |
| `correlation` | Spearman (default) or Pearson r with truth | FAIL if r < `min` |
| `sign_agreement` | rows where sign(est) ≠ sign(truth) among rows with `|truth| ≥ min_effect` (+ `where`), flip rate with Wilson 95% CI | FAIL if flips > `max_flips` or rate > `max_rate` |
| `fdr` | discoveries (`called`), false discoveries (`null`), observed FDR, power; one-sided binomial test of FDR > target | FAIL if FDR > `max_fdr` **and** binomial p < 0.05; WARN if above target but not significant |
| `pvalue_calibration` | KS test of null p-values vs Uniform(0,1); false-positive rate at α with binomial tail p | FAIL if FPR > α·`max_inflation` and p < 0.01 (anti-conservative); WARN if KS p < `min_ks_p` |
| `interval_coverage` | fraction of rows with truth in estimate ± z·SE, Wilson CI, SD of standardized errors | FAIL if the CI upper bound < `min_coverage`; WARN if the point estimate is below |
| `row_count`, `scalar`, `ids_preserved` | exact counts / values / identifier sets (dates-like mangled IDs are labelled) | exact, or within tolerance |

Using confidence intervals avoids flaky tests: `interval_coverage` only fails
when the *upper* 95% bound is below the target, so it fails on 0/27 (CI
0–12.5%) but not on 85/100.

## Oracle-free checks (also for user data)

| Check | Idea |
|---|---|
| `metamorphic` | a transformed input must give a predictable output: `equal` (row/sample order, renamed IDs), `negate` (swapped group labels), `same_sign`, `same_set`, `correlated` |
| `swing` | compares two columns of one output (e.g. MLE vs shrunken LFC) |
| `range`, `no_missing`, `unique_keys`, `expression` | invariants (`p ∈ [0,1]`, no NaN, `end > start`, `|shrunk| ≤ |MLE|` ...) |
| `deterministic` | identical outputs on rerun |
| `expect: {exit: nonzero}` | corrupted input must be rejected |

## Swing detection

"Wild swings" are values that move far more than their peers between two
estimates of the same quantity (two columns, or two tool versions on the same
input). For paired values `a` (reference) and `b`:

1. differences `d = b − a`;
2. robust z-scores `z = (d − median(d)) / (1.4826·MAD(d))`, which are not
   inflated by the outliers they are meant to find (when MAD is 0, the mean
   absolute deviation is used; if that is 0 too, any difference is extreme);
3. a **swing** is `|z| > z_threshold` (default 6) with a non-trivial absolute
   difference;
4. a **sign flip** is a row selected by `significant` (evaluated on the
   reference) whose sign differs and `|a| ≥ min_effect`;
5. also reported: Spearman correlation of `a` and `b`, two-sample KS p-value
   (distribution shift), rows added/removed (versions).

Decision: sign flips beyond `max_flips` FAIL. For cross-version comparisons
(`version_swing`), swings, added/removed rows or KS p < 1e-3 give WARN and
identical outputs PASS. Within-run swings are listed for review unless
`max_swings` is set.

## Metric lineage

Each metric is stored per version. When at least 4 versions exist, a version
whose value has |robust z| > 4 relative to all versions is flagged; between
consecutive versions a relative change > 25% is flagged. Flags appear as red
points in the report's metric trend charts and as `METRIC SWING` events.

## Mock data model (counts.negbinom)

* base means `μ_g ~ exp(N(mean_log, sd_log))`;
* dispersion `α_g = (a0 + a1/μ_g)·exp(N(0, dispersion_sd))` (DESeq2-style trend);
* size factors `s_j ~ exp(N(0, size_factor_sd))`;
* a `de_fraction` of genes get `log2FC ~ N(0, lfc_sd)` (|log2FC| ≥ `min_abs_lfc`);
* counts `K_gj ~ NB(mean = μ_g·s_j·2^(log2FC_g·x_j), dispersion α_g)`;
* optional single-sample outliers: `K_gj ← round((K_gj + 5)·U(spike_fold_min, spike_fold_max))`;
* optional zero inflation and gene-ID traps (Excel-mangled symbols, versioned Ensembl IDs).

Truth columns: `true_log2fc`, `is_de`, `is_null`, `spiked`, `spike_sample`,
`base_mean`, `dispersion`.
