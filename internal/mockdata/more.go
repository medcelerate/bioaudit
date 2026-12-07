package mockdata

import (
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

// Illumina TruSeq adapters as seen in read 1 / read 2 after the insert.
const (
	truseqR1 = "AGATCGGAAGAGCACACGTCTGAACTCCAGTCACATCACGATCTCGTATGCCGTCTTCTGCTTG"
	truseqR2 = "AGATCGGAAGAGCGTCGTGTAGGGAAAGAGTGTAGATCTCGGTGGTCGCCGTATCATTAAAAAA"
)

func init() {
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name: "fastq.adapters",
		Doc: "Paired-end FASTQs where many inserts are shorter than the read length, so reads run into " +
			"TruSeq adapters. Truth table keyed name/1, name/2 with the correct trimmed length " +
			"(min(insert, read length)); scalars n_pairs, n_adapter_pairs.",
		Outputs: []string{"reads_1", "reads_2"},
		Params: []sdk.ParamDoc{
			{Name: "pairs", Default: "5000"}, {Name: "read_length", Default: "150"},
			{Name: "insert_mean", Default: "160"}, {Name: "insert_sd", Default: "60"},
			{Name: "insert_min", Default: "30"}, {Name: "error_rate", Default: "0.002"},
			{Name: "adapter_r1", Default: "TruSeq read 1"}, {Name: "adapter_r2", Default: "TruSeq read 2"},
			{Name: "seed", Default: "1"},
		},
		Fn: genAdapters,
	})
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name: "chipseq.peaks",
		Doc: "ChIP-seq single-end reads (BED) with planted binding sites of varying strength over a uniform " +
			"background, plus an input control. Truth: peaks (chrom, start, end, fold) keyed chrom:start-end; " +
			"scalars genome_length, n_peaks.",
		Outputs: []string{"treatment", "control", "chromsizes"},
		Params: []sdk.ParamDoc{
			{Name: "chroms", Default: "2"}, {Name: "chrom_length", Default: "500000"},
			{Name: "peaks", Default: "60"}, {Name: "peak_width", Default: "300"},
			{Name: "background_reads", Default: "40000"}, {Name: "reads_per_peak_min", Default: "30"},
			{Name: "reads_per_peak_max", Default: "300"}, {Name: "fragment_length", Default: "200"},
			{Name: "read_length", Default: "50"}, {Name: "chr_prefix", Default: "chr"}, {Name: "seed", Default: "1"},
		},
		Fn: genChIP,
	})
}

func genAdapters(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	pairs, rl := p.Int("pairs", 5000), p.Int("read_length", 150)
	a1, a2 := p.String("adapter_r1", truseqR1), p.String("adapter_r2", truseqR2)
	if a1 == "TruSeq read 1" {
		a1 = truseqR1
	}
	if a2 == "TruSeq read 2" {
		a2 = truseqR2
	}
	errRate := p.Float("error_rate", 0.002)
	truth := sdk.NewTable("reads", "id", "insert", "trimmed_length", "has_adapter")
	var l1, l2 []string
	nAd := 0
	read := func(insert []byte, adapter string) ([]byte, []byte) {
		full := append(append([]byte(nil), insert...), adapter...)
		for len(full) < rl {
			full = append(full, 'A') // poly-A after the adapter, like real libraries
		}
		s := full[:rl]
		q := make([]byte, rl)
		for i := range s {
			q[i] = byte(33 + 30 + r.IntN(10))
			if r.Float64() < errRate {
				s[i] = "ACGT"[(indexByte("ACGT", s[i])+1+r.IntN(3))%4]
				q[i] = byte(33 + 12)
			}
		}
		return s, q
	}
	for i := 0; i < pairs; i++ {
		ins := int(math.Round(r.Normal(p.Float("insert_mean", 160), p.Float("insert_sd", 60))))
		ins = max(p.Int("insert_min", 30), min(ins, 1000))
		frag := randSeq(r, ins, 0.45)
		s1, q1 := read(frag, a1)
		s2, q2 := read(revcomp(frag), a2)
		name := fmt.Sprintf("pair%06d", i+1)
		l1 = append(l1, "@"+name, string(s1), "+", string(q1))
		l2 = append(l2, "@"+name, string(s2), "+", string(q2))
		tl := min(ins, rl)
		has := "0"
		if ins < rl {
			has = "1"
			nAd++
		}
		for m := 1; m <= 2; m++ {
			truth.AddRow(fmt.Sprintf("%s/%d", name, m), strconv.Itoa(ins), strconv.Itoa(tl), has)
		}
	}
	files := map[string]string{"reads_1": filepath.Join(ctx.OutDir, "reads_1.fq"), "reads_2": filepath.Join(ctx.OutDir, "reads_2.fq")}
	if err := writeLines(files["reads_1"], l1); err != nil {
		return nil, err
	}
	if err := writeLines(files["reads_2"], l2); err != nil {
		return nil, err
	}
	return &sdk.GenResult{Files: files, Truth: truth, TruthKey: "id",
		Scalars: map[string]float64{"n_pairs": float64(pairs), "n_adapter_pairs": float64(nAd)}}, nil
}

func genChIP(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	nc, L := p.Int("chroms", 2), p.Int("chrom_length", 500000)
	rl, fl := p.Int("read_length", 50), p.Int("fragment_length", 200)
	width := p.Int("peak_width", 300)
	names := make([]string, nc)
	for c := range names {
		names[c] = fmt.Sprintf("%s%d", p.String("chr_prefix", "chr"), c+1)
	}
	type peak struct{ c, start, end, reads int }
	var peaks []peak
	// non-overlapping peaks at least 5 kb apart
	for len(peaks) < p.Int("peaks", 60) {
		c := r.IntN(nc)
		st := 2000 + r.IntN(L-4000-width)
		ok := true
		for _, q := range peaks {
			if q.c == c && st < q.end+5000 && q.start < st+width+5000 {
				ok = false
				break
			}
		}
		if ok {
			n := p.Int("reads_per_peak_min", 30) + r.IntN(max(1, p.Int("reads_per_peak_max", 300)-p.Int("reads_per_peak_min", 30)+1))
			peaks = append(peaks, peak{c, st, st + width, n})
		}
	}
	type read struct {
		c, start int
		strand   byte
	}
	readAt := func(c, fragStart int) read {
		if r.IntN(2) == 0 {
			return read{c, fragStart, '+'}
		}
		return read{c, fragStart + fl - rl, '-'}
	}
	background := func(n int) []read {
		out := make([]read, 0, n)
		for i := 0; i < n; i++ {
			c := r.IntN(nc)
			out = append(out, readAt(c, r.IntN(L-fl)))
		}
		return out
	}
	treat := background(p.Int("background_reads", 40000))
	for _, pk := range peaks {
		for i := 0; i < pk.reads; i++ {
			center := pk.start + r.IntN(width)
			treat = append(treat, readAt(pk.c, max(0, center-fl/2)))
		}
	}
	ctrl := background(p.Int("background_reads", 40000))
	write := func(path string, rs []read) error {
		sort.Slice(rs, func(i, j int) bool {
			if rs[i].c != rs[j].c {
				return rs[i].c < rs[j].c
			}
			return rs[i].start < rs[j].start
		})
		lines := make([]string, len(rs))
		for i, x := range rs {
			lines[i] = fmt.Sprintf("%s\t%d\t%d\tr%d\t60\t%c", names[x.c], x.start, x.start+rl, i+1, x.strand)
		}
		return writeLines(path, lines)
	}
	files := map[string]string{"treatment": filepath.Join(ctx.OutDir, "treatment.bed"),
		"control": filepath.Join(ctx.OutDir, "control.bed"), "chromsizes": filepath.Join(ctx.OutDir, "genome.chrom.sizes")}
	if err := write(files["treatment"], treat); err != nil {
		return nil, err
	}
	if err := write(files["control"], ctrl); err != nil {
		return nil, err
	}
	var cs []string
	for _, n := range names {
		cs = append(cs, fmt.Sprintf("%s\t%d", n, L))
	}
	if err := writeLines(files["chromsizes"], cs); err != nil {
		return nil, err
	}
	bgPerBase := float64(p.Int("background_reads", 40000)) / float64(nc*L)
	truth := sdk.NewTable("peaks", "id", "chrom", "start", "end", "reads", "fold")
	sort.Slice(peaks, func(i, j int) bool {
		if peaks[i].c != peaks[j].c {
			return peaks[i].c < peaks[j].c
		}
		return peaks[i].start < peaks[j].start
	})
	for _, pk := range peaks {
		fold := (float64(pk.reads)/float64(width+fl) + bgPerBase) / bgPerBase
		truth.AddRow(fmt.Sprintf("%s:%d-%d", names[pk.c], pk.start, pk.end), names[pk.c], strconv.Itoa(pk.start),
			strconv.Itoa(pk.end), strconv.Itoa(pk.reads), sdk.FormatFloat(math.Round(fold*10)/10))
	}
	return &sdk.GenResult{Files: files, Truth: truth, TruthKey: "id",
		Scalars: map[string]float64{"genome_length": float64(nc * L), "n_peaks": float64(len(peaks))}}, nil
}
