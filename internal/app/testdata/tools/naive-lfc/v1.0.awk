# naive log2 fold change B vs A per gene (correct)
BEGIN { FS = OFS = "\t" }
NR == FNR { if (FNR > 1) grp[$1] = $2; next }
FNR == 1 { for (i = 2; i <= NF; i++) col[i] = $i; print "gene", "log2fc", "maxcount"; next }
{
  sa = sb = na = nb = mx = 0
  for (i = 2; i <= NF; i++) {
    if (grp[col[i]] == "A") { sa += $i; na++ } else { sb += $i; nb++ }
    if ($i > mx) mx = $i
  }
  print $1, log((sb / nb + 1) / (sa / na + 1)) / log(2), mx
}
