package mockdata

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

func init() {
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name: "bed.intervals",
		Doc: "BED intervals with overlaps and book-ended neighbours. Truth: the merged " +
			"interval set (key chrom:start-end) and scalars merged_count, merged_bp, input_count.",
		Outputs: []string{"intervals"},
		Params: []sdk.ParamDoc{
			{Name: "n", Default: "500", Doc: "number of intervals"},
			{Name: "chroms", Default: "3", Doc: "number of chromosomes"},
			{Name: "chrom_length", Default: "1000000", Doc: "chromosome length"},
			{Name: "len_min", Default: "50", Doc: "minimum interval length"},
			{Name: "len_max", Default: "5000", Doc: "maximum interval length"},
			{Name: "bookended_fraction", Default: "0.05", Doc: "fraction of intervals placed end-to-start against another"},
			{Name: "sorted", Default: "true", Doc: "write sorted by chrom,start"},
			{Name: "chr_prefix", Default: "chr", Doc: "chromosome name prefix"},
			{Name: "seed", Default: "1", Doc: "random seed"},
		},
		Fn: genBED,
	})
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name: "sam.alignments",
		Doc: "SAM file with known flag composition (paired reads, unmapped, duplicates, " +
			"secondary, supplementary). Truth scalars match `samtools flagstat` fields.",
		Outputs: []string{"alignments"},
		Params: []sdk.ParamDoc{
			{Name: "pairs", Default: "1000", Doc: "number of read pairs"},
			{Name: "unmapped_fraction", Default: "0.05", Doc: "per-read unmapped probability"},
			{Name: "duplicate_fraction", Default: "0.08", Doc: "fraction of pairs marked duplicate"},
			{Name: "secondary", Default: "40", Doc: "number of secondary alignments"},
			{Name: "supplementary", Default: "25", Doc: "number of supplementary alignments"},
			{Name: "improper_fraction", Default: "0.1", Doc: "fraction of mapped pairs not properly paired"},
			{Name: "diff_chrom_fraction", Default: "0.03", Doc: "fraction of mapped pairs with mates on different chromosomes"},
			{Name: "read_length", Default: "100", Doc: "read length"},
			{Name: "seed", Default: "1", Doc: "random seed"},
		},
		Fn: genSAM,
	})
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name: "fastq.reads",
		Doc: "FASTQ reads (Phred+33) with controlled length, GC content and quality. " +
			"Truth scalars: n_reads, total_bases, gc_fraction, mean_quality, n_bases_q30; " +
			"per-read truth keyed by read id.",
		Outputs: []string{"reads"},
		Params: []sdk.ParamDoc{
			{Name: "n", Default: "2000", Doc: "number of reads"},
			{Name: "length", Default: "150", Doc: "read length"},
			{Name: "length_jitter", Default: "0", Doc: "random trimming up to this many bases"},
			{Name: "gc", Default: "0.45", Doc: "GC probability"},
			{Name: "mean_quality", Default: "32", Doc: "mean base quality"},
			{Name: "n_fraction", Default: "0", Doc: "fraction of N bases"},
			{Name: "seed", Default: "1", Doc: "random seed"},
		},
		Fn: genFASTQ,
	})
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name:    "fasta.sequences",
		Doc:     "FASTA with known sequence lengths and GC; truth keyed by sequence name (length, gc).",
		Outputs: []string{"sequences"},
		Params: []sdk.ParamDoc{
			{Name: "n", Default: "20", Doc: "number of sequences"},
			{Name: "len_min", Default: "100", Doc: "minimum length"},
			{Name: "len_max", Default: "10000", Doc: "maximum length"},
			{Name: "line_width", Default: "60", Doc: "bases per line"},
			{Name: "gc", Default: "0.42", Doc: "GC probability"},
			{Name: "lowercase_fraction", Default: "0", Doc: "fraction of soft-masked bases"},
			{Name: "seed", Default: "1", Doc: "random seed"},
		},
		Fn: genFASTA,
	})
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name: "vcf.variants",
		Doc: "VCF 4.2 with known SNP/indel counts and transition/transversion ratio. " +
			"Truth scalars: n_records, n_snps, n_indels, n_mnps, n_multiallelic, ts, tv.",
		Outputs: []string{"variants"},
		Params: []sdk.ParamDoc{
			{Name: "n", Default: "1000", Doc: "number of records"},
			{Name: "indel_fraction", Default: "0.12", Doc: "fraction of indel records"},
			{Name: "titv", Default: "2.1", Doc: "target transition/transversion ratio"},
			{Name: "multiallelic_fraction", Default: "0.02", Doc: "fraction of SNP records with two ALT alleles"},
			{Name: "chroms", Default: "2", Doc: "number of chromosomes"},
			{Name: "seed", Default: "1", Doc: "random seed"},
		},
		Fn: genVCF,
	})
}

type interval struct {
	chrom      string
	start, end int
}

func genBED(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	n := p.Int("n", 500)
	nc := p.Int("chroms", 3)
	clen := p.Int("chrom_length", 1_000_000)
	lmin, lmax := p.Int("len_min", 50), p.Int("len_max", 5000)
	prefix := p.String("chr_prefix", "chr")
	be := p.Float("bookended_fraction", 0.05)
	var ivs []interval
	for i := 0; i < n; i++ {
		l := lmin + r.IntN(max(1, lmax-lmin+1))
		if len(ivs) > 0 && r.Float64() < be {
			prev := ivs[r.IntN(len(ivs))]
			if prev.end+l <= clen {
				ivs = append(ivs, interval{prev.chrom, prev.end, prev.end + l})
				continue
			}
		}
		c := fmt.Sprintf("%s%d", prefix, 1+r.IntN(nc))
		s := r.IntN(max(1, clen-l))
		ivs = append(ivs, interval{c, s, s + l})
	}
	sorted := append([]interval(nil), ivs...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].chrom != sorted[j].chrom {
			return sorted[i].chrom < sorted[j].chrom
		}
		if sorted[i].start != sorted[j].start {
			return sorted[i].start < sorted[j].start
		}
		return sorted[i].end < sorted[j].end
	})
	write := ivs
	if p.Bool("sorted", true) {
		write = sorted
	}
	var lines []string
	for _, iv := range write {
		lines = append(lines, fmt.Sprintf("%s\t%d\t%d", iv.chrom, iv.start, iv.end))
	}
	path := filepath.Join(ctx.OutDir, "intervals.bed")
	if err := writeLines(path, lines); err != nil {
		return nil, err
	}
	// merge: overlapping or book-ended (start <= current end)
	truth := sdk.NewTable("truth", "id", "chrom", "start", "end", "length")
	var merged []interval
	for _, iv := range sorted {
		if k := len(merged) - 1; k >= 0 && merged[k].chrom == iv.chrom && iv.start <= merged[k].end {
			merged[k].end = max(merged[k].end, iv.end)
			continue
		}
		merged = append(merged, iv)
	}
	bp := 0
	for _, m := range merged {
		bp += m.end - m.start
		truth.AddRow(fmt.Sprintf("%s:%d-%d", m.chrom, m.start, m.end), m.chrom, strconv.Itoa(m.start), strconv.Itoa(m.end), strconv.Itoa(m.end-m.start))
	}
	return &sdk.GenResult{
		Files: map[string]string{"intervals": path}, Truth: truth, TruthKey: "id",
		Scalars: map[string]float64{"input_count": float64(n), "merged_count": float64(len(merged)), "merged_bp": float64(bp)},
	}, nil
}

const (
	fPaired = 0x1
	fProper = 0x2
	fUnmap  = 0x4
	fMUnmap = 0x8
	fRev    = 0x10
	fMRev   = 0x20
	fRead1  = 0x40
	fRead2  = 0x80
	fSecond = 0x100
	fDup    = 0x400
	fSupp   = 0x800
)

func randSeq(r *stats.RNG, n int, gc float64) []byte {
	b := make([]byte, n)
	for i := range b {
		if r.Float64() < gc {
			b[i] = "GC"[r.IntN(2)]
		} else {
			b[i] = "AT"[r.IntN(2)]
		}
	}
	return b
}

func genSAM(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	pairs := p.Int("pairs", 1000)
	rl := p.Int("read_length", 100)
	chroms := []string{"chr1", "chr2"}
	clen := 1_000_000
	var recs []string
	sc := map[string]float64{}
	inc := func(k string) { sc[k]++ }
	qual := strings.Repeat("I", rl)
	cigar := fmt.Sprintf("%dM", rl)
	type mapped struct {
		chrom string
		pos   int
	}
	var mappedReads []mapped
	for i := 0; i < pairs; i++ {
		name := fmt.Sprintf("read%06d", i)
		u1 := r.Float64() < p.Float("unmapped_fraction", 0.05)
		u2 := r.Float64() < p.Float("unmapped_fraction", 0.05)
		dup := r.Float64() < p.Float("duplicate_fraction", 0.08)
		c1, c2 := chroms[r.IntN(2)], ""
		pos1 := 1 + r.IntN(clen-1000)
		c2 = c1
		if r.Float64() < p.Float("diff_chrom_fraction", 0.03) {
			c2 = chroms[(indexOf(chroms, c1)+1)%2]
		}
		pos2 := pos1 + 200 + r.IntN(300)
		proper := !u1 && !u2 && c1 == c2 && r.Float64() >= p.Float("improper_fraction", 0.1)
		for mate := 0; mate < 2; mate++ {
			flag := fPaired
			um, mum := u1, u2
			chrom, pos, mchrom, mpos := c1, pos1, c2, pos2
			if mate == 1 {
				um, mum = u2, u1
				chrom, pos, mchrom, mpos = c2, pos2, c1, pos1
				flag |= fRead2 | fRev
			} else {
				flag |= fRead1 | fMRev
			}
			if um {
				flag |= fUnmap
			}
			if mum {
				flag |= fMUnmap
			}
			if proper {
				flag |= fProper
			}
			if dup {
				flag |= fDup
			}
			// SAM conventions for unmapped reads: place with mapped mate.
			rname, rpos, mq, cg := chrom, pos, 60, cigar
			if um {
				mq, cg = 0, "*"
				if !mum {
					rname, rpos = mchrom, mpos
				} else {
					rname, rpos = "*", 0
				}
			}
			mname, mp := mchrom, mpos
			if mum {
				if !um {
					mname, mp = rname, rpos
				} else {
					mname, mp = "*", 0
				}
			}
			rnext := mname
			if mname == rname && mname != "*" {
				rnext = "="
			}
			recs = append(recs, fmt.Sprintf("%s\t%d\t%s\t%d\t%d\t%s\t%s\t%d\t0\t%s\t%s",
				name, flag, rname, rpos, mq, cg, rnext, mp, randSeq(r, rl, 0.45), qual))
			// truth (primary records)
			inc("total")
			inc("primary")
			inc("paired")
			if mate == 0 {
				inc("read1")
			} else {
				inc("read2")
			}
			if dup {
				inc("duplicates")
				inc("primary_duplicates")
			}
			if !um {
				inc("mapped")
				inc("primary_mapped")
				mappedReads = append(mappedReads, mapped{chrom, pos})
				if proper {
					inc("properly_paired")
				}
				if !mum {
					inc("with_mate_mapped")
					if mchrom != chrom {
						inc("mate_diff_chr")
					}
				} else {
					inc("singletons")
				}
			}
		}
	}
	addExtra := func(n int, flag int, key string) {
		for i := 0; i < n && len(mappedReads) > 0; i++ {
			m := mappedReads[r.IntN(len(mappedReads))]
			recs = append(recs, fmt.Sprintf("extra_%s_%d\t%d\t%s\t%d\t0\t%s\t*\t0\t0\t%s\t%s",
				key, i, flag, m.chrom, m.pos, cigar, randSeq(r, rl, 0.45), qual))
			inc("total")
			inc(key)
			inc("mapped")
		}
	}
	addExtra(p.Int("secondary", 40), fSecond, "secondary")
	addExtra(p.Int("supplementary", 25), fSupp, "supplementary")
	for _, k := range []string{"total", "primary", "secondary", "supplementary", "duplicates", "primary_duplicates", "mapped",
		"primary_mapped", "paired", "read1", "read2", "properly_paired", "with_mate_mapped", "singletons", "mate_diff_chr"} {
		if _, ok := sc[k]; !ok {
			sc[k] = 0
		}
	}
	header := []string{"@HD\tVN:1.6\tSO:unsorted"}
	for _, c := range chroms {
		header = append(header, fmt.Sprintf("@SQ\tSN:%s\tLN:%d", c, clen))
	}
	header = append(header, "@PG\tID:bioaudit\tPN:bioaudit-mockdata")
	path := filepath.Join(ctx.OutDir, "alignments.sam")
	if err := writeLines(path, append(header, recs...)); err != nil {
		return nil, err
	}
	return &sdk.GenResult{Files: map[string]string{"alignments": path}, Scalars: sc}, nil
}

func indexOf(xs []string, s string) int {
	for i, x := range xs {
		if x == s {
			return i
		}
	}
	return -1
}

func genFASTQ(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	n := p.Int("n", 2000)
	L := p.Int("length", 150)
	jit := p.Int("length_jitter", 0)
	gc := p.Float("gc", 0.45)
	mq := p.Float("mean_quality", 32)
	nf := p.Float("n_fraction", 0)
	path := filepath.Join(ctx.OutDir, "reads.fastq")
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w := bufio.NewWriter(f)
	truth := sdk.NewTable("truth", "id", "length", "gc", "mean_quality")
	var totalBases, gcBases, acgtBases, q30 int
	var qsum float64
	for i := 0; i < n; i++ {
		l := L - r.IntN(jit+1)
		seq := randSeq(r, l, gc)
		qs := make([]byte, l)
		g, acgt := 0, 0
		var rq float64
		for j := range seq {
			if nf > 0 && r.Float64() < nf {
				seq[j] = 'N'
			}
			if seq[j] == 'G' || seq[j] == 'C' {
				g++
			}
			if seq[j] != 'N' {
				acgt++
			}
			q := int(math.Round(r.Normal(mq, 4) - 6*float64(j)/float64(max(l, 1))))
			q = max(2, min(41, q))
			if seq[j] == 'N' {
				q = 2
			}
			if q >= 30 {
				q30++
			}
			qs[j] = byte(q + 33)
			rq += float64(q)
			qsum += float64(q)
		}
		id := fmt.Sprintf("read%06d", i+1)
		fmt.Fprintf(w, "@%s\n%s\n+\n%s\n", id, seq, qs)
		totalBases += l
		gcBases += g
		acgtBases += acgt
		truth.AddRow(id, strconv.Itoa(l), sdk.FormatFloat(float64(g)/float64(max(acgt, 1))), sdk.FormatFloat(rq/float64(l)))
	}
	if err := w.Flush(); err != nil {
		return nil, err
	}
	f.Close()
	return &sdk.GenResult{
		Files: map[string]string{"reads": path}, Truth: truth, TruthKey: "id",
		Scalars: map[string]float64{
			"n_reads": float64(n), "total_bases": float64(totalBases),
			"gc_fraction":  float64(gcBases) / float64(max(acgtBases, 1)),
			"mean_quality": qsum / float64(max(totalBases, 1)), "n_bases_q30": float64(q30),
		},
	}, nil
}

func genFASTA(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	n := p.Int("n", 20)
	lmin, lmax := p.Int("len_min", 100), p.Int("len_max", 10000)
	width := p.Int("line_width", 60)
	lower := p.Float("lowercase_fraction", 0)
	var lines []string
	truth := sdk.NewTable("truth", "name", "length", "gc")
	total := 0
	for i := 0; i < n; i++ {
		l := lmin + r.IntN(max(1, lmax-lmin+1))
		seq := randSeq(r, l, p.Float("gc", 0.42))
		g := 0
		for j := range seq {
			if seq[j] == 'G' || seq[j] == 'C' {
				g++
			}
			if lower > 0 && r.Float64() < lower {
				seq[j] = seq[j] + 32
			}
		}
		name := fmt.Sprintf("seq%03d", i+1)
		lines = append(lines, ">"+name+" mock sequence")
		for s := 0; s < l; s += width {
			lines = append(lines, string(seq[s:min(l, s+width)]))
		}
		total += l
		truth.AddRow(name, strconv.Itoa(l), sdk.FormatFloat(float64(g)/float64(l)))
	}
	path := filepath.Join(ctx.OutDir, "sequences.fa")
	if err := writeLines(path, lines); err != nil {
		return nil, err
	}
	return &sdk.GenResult{Files: map[string]string{"sequences": path}, Truth: truth, TruthKey: "name",
		Scalars: map[string]float64{"n_sequences": float64(n), "total_length": float64(total)}}, nil
}

var transitions = map[byte]byte{'A': 'G', 'G': 'A', 'C': 'T', 'T': 'C'}
var transversions = map[byte][]byte{'A': {'C', 'T'}, 'G': {'C', 'T'}, 'C': {'A', 'G'}, 'T': {'A', 'G'}}

func genVCF(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	n := p.Int("n", 1000)
	nc := p.Int("chroms", 2)
	titv := p.Float("titv", 2.1)
	pts := titv / (1 + titv)
	sc := map[string]float64{"n_records": float64(n), "n_snps": 0, "n_indels": 0, "n_mnps": 0, "n_multiallelic": 0, "ts": 0, "tv": 0}
	type rec struct {
		chrom    int
		pos      int
		ref, alt string
	}
	var recs []rec
	used := map[string]bool{}
	for len(recs) < n {
		c := 1 + r.IntN(nc)
		pos := 1 + r.IntN(5_000_000)
		key := fmt.Sprintf("%d:%d", c, pos)
		if used[key] {
			continue
		}
		used[key] = true
		ref := "ACGT"[r.IntN(4)]
		if r.Float64() < p.Float("indel_fraction", 0.12) {
			ins := randSeq(r, 1+r.IntN(5), 0.5)
			if r.IntN(2) == 0 {
				recs = append(recs, rec{c, pos, string(ref), string(ref) + string(ins)})
			} else {
				recs = append(recs, rec{c, pos, string(ref) + string(ins), string(ref)})
			}
			sc["n_indels"]++
			continue
		}
		pick := func() byte {
			if r.Float64() < pts {
				sc["ts"]++
				return transitions[ref]
			}
			sc["tv"]++
			return transversions[ref][r.IntN(2)]
		}
		alt := string(pick())
		if r.Float64() < p.Float("multiallelic_fraction", 0.02) {
			for {
				a2 := pick()
				if string(a2) != alt {
					alt += "," + string(a2)
					break
				}
				// undo the count of a duplicate pick
				if transitions[ref] == a2 {
					sc["ts"]--
				} else {
					sc["tv"]--
				}
			}
			sc["n_multiallelic"]++
		}
		sc["n_snps"]++
		recs = append(recs, rec{c, pos, string(ref), alt})
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].chrom != recs[j].chrom {
			return recs[i].chrom < recs[j].chrom
		}
		return recs[i].pos < recs[j].pos
	})
	lines := []string{"##fileformat=VCFv4.2", "##source=bioaudit-mockdata"}
	for c := 1; c <= nc; c++ {
		lines = append(lines, fmt.Sprintf("##contig=<ID=chr%d,length=5000100>", c))
	}
	lines = append(lines,
		`##INFO=<ID=DP,Number=1,Type=Integer,Description="Depth">`,
		`##FORMAT=<ID=GT,Number=1,Type=String,Description="Genotype">`,
		"#CHROM\tPOS\tID\tREF\tALT\tQUAL\tFILTER\tINFO\tFORMAT\tSAMPLE1")
	for i, v := range recs {
		gt := []string{"0/1", "1/1", "0/1"}[r.IntN(3)]
		lines = append(lines, fmt.Sprintf("chr%d\t%d\tvar%d\t%s\t%s\t%d\tPASS\tDP=%d\tGT\t%s",
			v.chrom, v.pos, i+1, v.ref, v.alt, 20+r.IntN(80), 10+r.IntN(90), gt))
	}
	path := filepath.Join(ctx.OutDir, "variants.vcf")
	if err := writeLines(path, lines); err != nil {
		return nil, err
	}
	if sc["tv"] > 0 {
		sc["titv"] = sc["ts"] / sc["tv"]
	}
	return &sdk.GenResult{Files: map[string]string{"variants": path}, Scalars: sc}, nil
}
