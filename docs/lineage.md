# Version lineage

Every `bioaudit run` appends a record to `tools/<tool>/lineage/runs.jsonl`
(override with `--lineage-dir`) and stores the parsed outputs of each test in
`tools/<tool>/lineage/snapshots/<version>/<test>/`. Records contain the verdict,
detected version, static finding fingerprints, every check status with its
observed value, metrics and output digests.

```bash
bioaudit run pydeseq2 --all-versions     # oldest → newest
bioaudit lineage pydeseq2
bioaudit lineage pydeseq2 --json
```

```
VERSION  VERDICT  STATIC  TESTS  LAST RUN
0.4.12   WARN     4       8      2026-12-07 17:18
0.5.4    WARN     4       8      2026-12-07 17:20
0.6.0    WARN     5       8      2026-12-07 17:21
0.7.0    WARN     6       8      2026-12-07 17:22

Events:
  • FIXED spike-4v4-control/shrinkage-never-inflates: fails in 0.4.12, passes in 0.5.4
  • METRIC SWING clean-4v4/median_abs_lfc_shrunk in 0.4.12: robust z = 106.7 vs other versions
  • PRESENT SINCE OLDEST TESTED VERSION 0.4.12: spike-8v8/shrink-sign-vs-mle
  ...
Check history (P pass, W warn, F fail, x xfail, X xpass, E error, . not run):
CHECK                                       0.4.12  0.5.4  0.6.0  0.7.0  NOTE
spike-8v8/shrink-sign-vs-mle                x       x      x      x      present since 0.4.12
spike-4v4-control/shrinkage-never-inflates  x       P      P      P      present since 0.4.12 fixed in 0.5.4
```

## What lineage answers

* **When did a check start failing?** For each `test/check`, the first
  failing version after a passing one is reported as `introduced in X (last
  good Y)`; failures in the oldest tested version are `present since X`;
  a later pass is `fixed in Z`.
* **When did a static finding appear?** Findings are fingerprinted
  independently of line numbers: first seen, last seen, gone in.
* **Did outputs change?** Output digests per version show exactly where the
  numbers changed.
* **Did a summary metric jump?** See [statistics.md](statistics.md#metric-lineage).

## Cross-version swing checks

When the previous version (in version order) has a snapshot for the same
test, every keyed output is compared row by row (`version_swing:<output>.<col>`
checks): sign flips of significant rows, extreme swings, distribution shifts,
rows added/removed. This works for user datasets too, which tells you whether
upgrading would change *your* conclusions.

## Partial runs

Runs with `--test` or `--only` are recorded as partial and merged over the
latest full run of that version, so they refine rather than replace history.

## Bisecting

Lineage only knows versions you ran. To narrow a regression, add
intermediate versions to `versions.matrix` (or pass several `--version`) and
rerun; existing environments and source checkouts are cached.
