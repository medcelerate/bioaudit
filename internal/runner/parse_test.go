package runner

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/medcelerate/bioaudit/internal/spec"
)

func write(t *testing.T, name, content string, gz bool) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	f, _ := os.Create(p)
	if gz {
		zw := gzip.NewWriter(f)
		zw.Write([]byte(content))
		zw.Close()
	} else {
		f.WriteString(content)
	}
	f.Close()
	return p
}

const vcf = `##fileformat=VCFv4.2
#CHROM	POS	ID	REF	ALT	QUAL	FILTER	INFO	FORMAT	S1
chr1	100	.	A	G	50	PASS	.	GT:DP	0/1:20
chr1	200	.	AT	A	40	PASS	.	GT	1/1
chr1	300	.	C	T,G	30	PASS	.	GT	1/2
chr1	400	.	C	<NON_REF>	.	.	.	GT	0/0
`

func TestParseVCFgz(t *testing.T) {
	p := write(t, "calls.vcf.gz", vcf, true)
	tb, err := ParseOutput(&spec.Output{Name: "calls", Format: "vcf"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if tb.Len() != 4 {
		t.Fatalf("want 4 allele rows (multi-allelic split, <NON_REF> dropped), got %d", tb.Len())
	}
	want := [][3]string{{"chr1:100:A:G", "snp", "het"}, {"chr1:200:AT:A", "indel", "hom_alt"}, {"chr1:300:C:T", "snp", "het"}, {"chr1:300:C:G", "snp", "het"}}
	for i, w := range want {
		if tb.Value(i, "id") != w[0] || tb.Value(i, "vtype") != w[1] || tb.Value(i, "gt_class") != w[2] {
			t.Errorf("row %d: %v", i, tb.Rows[i][len(tb.Rows[i])-5:])
		}
	}
}

func TestParseSAMAndPicardAndDerive(t *testing.T) {
	sam := "@HD\tVN:1.6\nr1\t99\tchr1\t10\t60\t5M\t=\t50\t45\tACGTA\tIIIII\tNH:i:1\nr1\t147\tchr1\t50\t60\t5M\t=\t10\t-45\tACGTA\tIIIII\n"
	tb, err := ParseOutput(&spec.Output{Name: "aln", Format: "sam"}, write(t, "a.sam", sam, false))
	if err != nil || tb.Value(0, "id") != "r1/1" || tb.Value(1, "id") != "r1/2" || tb.Value(0, "NH") != "1" {
		t.Fatalf("sam: %v %+v", err, tb)
	}
	pm := "## htsjdk.samtools.metrics.StringHeader\n# x\n\n## METRICS CLASS\tpicard.X\nCATEGORY\tTOTAL_READS\nPAIR\t2000\n\n## HISTOGRAM\nbin\tn\n"
	tb, err = ParseOutput(&spec.Output{Name: "m", Format: "picard_metrics"}, write(t, "m.txt", pm, false))
	if err != nil || tb.Value(0, "TOTAL_READS") != "2000" || tb.Len() != 1 {
		t.Fatalf("picard: %v %+v", err, tb)
	}
	sj := "chr1\t100\t200\t1\nchr2\t5\t9\t2\n"
	tb, err = ParseOutput(&spec.Output{Name: "sj", Format: "tsv", NoHead: true, Columns: []string{"chrom", "start", "end", "strand"},
		Derive: map[string]string{"id": "{chrom}:{start}-{end}"}}, write(t, "SJ.out.tab", sj, false))
	if err != nil || tb.Value(1, "id") != "chr2:5-9" {
		t.Fatalf("derive: %v %+v", err, tb)
	}
	if _, err := ParseOutput(&spec.Output{Name: "sj", Format: "tsv", Derive: map[string]string{"id": "{nope}"}}, write(t, "x", "a\n1\n", false)); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("want derive error, got %v", err)
	}
}
