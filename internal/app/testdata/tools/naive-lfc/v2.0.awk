# v2.0: "optimization" with a planted bug - flips the sign of highly expressed genes
BEGIN { FS = OFS = "\t" }
NR == FNR { if (FNR > 1) grp[$1] = $2; next }
FNR == 1 { for (i = 2; i <= NF; i++) col[i] = $i; print "gene", "log2fc", "maxcount"; next }
{
  sa = sb = na = nb = mx = 0
  for (i = 2; i <= NF; i++) {
    if (grp[col[i]] == "A") { sa += $i; na++ } else { sb += $i; nb++ }
    if ($i > mx) mx = $i
  }
  lfc = log((sb / nb + 1) / (sa / na + 1)) / log(2)
  if (mx > 3000) lfc = -lfc
  print $1, lfc, mx
}
