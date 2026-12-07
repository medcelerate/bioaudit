# Your own data for pydeseq2

One folder per dataset with `counts.tsv` (genes x samples, first column gene id,
integer counts) and `metadata.tsv` (first column sample id, a `condition` column with
two levels). Optional `dataset.yaml` to rename inputs or add a truth table.
See docs/user-data.md. `example-outliers/` is mock data showing a positive result.
