package mockdata

import (
	"math"
	"os"
	"strings"
	"testing"

	"github.com/medcelerate/bioaudit/pkg/sdk"
)

func gen(t *testing.T, name string, params sdk.Args) *sdk.GenResult {
	t.Helper()
	g, ok := sdk.LookupGenerator(name)
	if !ok {
		t.Fatalf("generator %s not registered", name)
	}
	res, err := g.Fn(&sdk.GenContext{OutDir: t.TempDir(), Params: params, Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCountsGenerator(t *testing.T) {
	res := gen(t, "counts.negbinom", sdk.Args{"genes": int64(300), "samples_per_group": int64(3), "spikes": int64(10), "gene_ids": "excel_traps"})
	c, err := sdk.ReadDelimited("counts", res.Files["counts"], sdk.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Len() != 300 || len(c.Columns) != 7 {
		t.Fatalf("counts shape %dx%d", c.Len(), len(c.Columns))
	}
	if c.Value(0, "gene") != "SEPT1" {
		t.Fatalf("expected excel trap gene first, got %s", c.Value(0, "gene"))
	}
	if res.Scalars["n_de"] != 30 || res.Truth.Len() != 300 {
		t.Fatalf("truth wrong: %v", res.Scalars)
	}
	spiked, _ := res.Truth.Floats("spiked")
	sum := 0.0
	for _, v := range spiked {
		sum += v
	}
	if sum != 10 {
		t.Fatalf("spiked = %v", sum)
	}
	// reproducible
	res2 := gen(t, "counts.negbinom", sdk.Args{"genes": int64(300), "samples_per_group": int64(3), "spikes": int64(10), "gene_ids": "excel_traps"})
	a, _ := os.ReadFile(res.Files["counts"])
	b, _ := os.ReadFile(res2.Files["counts"])
	if string(a) != string(b) {
		t.Fatal("same seed produced different data")
	}
}

func TestBEDMergeTruth(t *testing.T) {
	res := gen(t, "bed.intervals", sdk.Args{"n": int64(200), "chrom_length": int64(20000)})
	if res.Scalars["merged_count"] >= 200 || res.Scalars["merged_count"] < 1 {
		t.Fatalf("expected overlaps to merge: %v", res.Scalars)
	}
	starts, _ := res.Truth.Floats("start")
	ends, _ := res.Truth.Floats("end")
	chroms, _ := res.Truth.Strings("chrom")
	for i := 1; i < len(starts); i++ {
		if chroms[i] == chroms[i-1] && starts[i] <= ends[i-1] {
			t.Fatalf("merged intervals still overlap/book-end at %d", i)
		}
	}
}

func TestSAMTruth(t *testing.T) {
	res := gen(t, "sam.alignments", sdk.Args{"pairs": int64(100)})
	data, _ := os.ReadFile(res.Files["alignments"])
	n := 0
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !strings.HasPrefix(l, "@") {
			n++
		}
	}
	if float64(n) != res.Scalars["total"] || res.Scalars["primary"] != 200 {
		t.Fatalf("records %d vs truth %v", n, res.Scalars)
	}
}

func TestVCFandFASTQ(t *testing.T) {
	v := gen(t, "vcf.variants", sdk.Args{"n": int64(2000)})
	if v.Scalars["n_snps"]+v.Scalars["n_indels"] != 2000 || math.Abs(v.Scalars["titv"]-2.1) > 0.4 {
		t.Fatalf("vcf truth: %v", v.Scalars)
	}
	f := gen(t, "fastq.reads", sdk.Args{"n": int64(500), "gc": 0.6})
	if math.Abs(f.Scalars["gc_fraction"]-0.6) > 0.02 {
		t.Fatalf("fastq gc: %v", f.Scalars)
	}
}

func TestTransforms(t *testing.T) {
	res := gen(t, "counts.negbinom", sdk.Args{"genes": int64(50)})
	out := t.TempDir()
	tr, _ := sdk.LookupTransform("swap_labels")
	files, err := tr.Fn(&sdk.TransformContext{Files: res.Files, OutDir: out, Args: sdk.Args{"input": "metadata"}, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := sdk.ReadDelimited("m", files["metadata"], sdk.ReadOptions{})
	if m.Value(0, "condition") != "B" {
		t.Fatalf("labels not swapped: %v", m.Rows)
	}
	pr, _ := sdk.LookupTransform("permute_rows")
	files, err = pr.Fn(&sdk.TransformContext{Files: res.Files, OutDir: t.TempDir(), Args: sdk.Args{"input": "counts"}, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := sdk.ReadDelimited("c", files["counts"], sdk.ReadOptions{})
	if c.Len() != 50 || c.Columns[0] != "gene" {
		t.Fatal("permute_rows broke the file")
	}
}
