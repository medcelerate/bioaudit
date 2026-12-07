package mockdata

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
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
		Name: "genome.variants",
		Doc: "A coherent germline variant-calling dataset: reference FASTA, paired-end reads simulated " +
			"from two haplotypes carrying planted SNPs and indels (coordinate-sorted SAM with read groups, " +
			"correct CIGARs and sequencing errors), the truth VCF, a Picard interval_list and a BED of targets. " +
			"Indels are placed so their representation is unambiguous (no left/right shifting). " +
			"Also unaligned paired FASTQs of the same reads. Truth: one row per variant keyed by CHROM:POS:REF:ALT " +
			"with vtype and gt_class; table `reads` with every read's true chrom/POS (name/1, name/2); scalars " +
			"duplicate_pairs (Picard definition) and planted_duplicate_pairs.",
		Outputs: []string{"reference", "reads", "reads_1", "reads_2", "truth_vcf", "intervals", "targets"},
		Params: []sdk.ParamDoc{
			{Name: "chroms", Default: "2"}, {Name: "chrom_length", Default: "20000"},
			{Name: "chr_prefix", Default: "chr"}, {Name: "gc", Default: "0.42"},
			{Name: "snp_rate", Default: "0.002", Doc: "SNPs per bp"},
			{Name: "indel_rate", Default: "0.0004", Doc: "indels per bp"},
			{Name: "max_indel", Default: "4", Doc: "maximum indel length"},
			{Name: "hom_fraction", Default: "0.35", Doc: "fraction of homozygous-alt variants"},
			{Name: "coverage", Default: "30"}, {Name: "read_length", Default: "100"},
			{Name: "fragment_mean", Default: "300"}, {Name: "fragment_sd", Default: "30"},
			{Name: "error_rate", Default: "0.001", Doc: "per-base substitution error rate"},
			{Name: "read_groups", Default: "true", Doc: "add @RG and RG:Z tags (GATK requires them)"},
			{Name: "duplicate_fraction", Default: "0", Doc: "fraction of fragments given an exact PCR-duplicate copy"},
			{Name: "sample", Default: "sample1"}, {Name: "seed", Default: "1"},
		},
		Fn: genGenome,
	})
	sdk.RegisterAdapter(sdk.AdapterInfo{
		Name: "fasta_index",
		Doc:  "Copies a FASTA and writes its samtools-compatible .fai index and a Picard/GATK .dict sequence dictionary (with MD5s) next to it.",
		Fn:   fastaIndex,
	})
}

type variant struct {
	chrom    int
	pos      int // 0-based position of the anchor/SNP base
	ref, alt string
	hom      bool
	hap      int // phase for het variants
}

func (v variant) vtype() string {
	switch {
	case len(v.ref) == 1 && len(v.alt) == 1:
		return "snp"
	case len(v.ref) != len(v.alt):
		return "indel"
	}
	return "mnp"
}

var comp = map[byte]byte{'A': 'T', 'C': 'G', 'G': 'C', 'T': 'A', 'N': 'N'}

func revcomp(s []byte) []byte {
	out := make([]byte, len(s))
	for i, c := range s {
		out[len(s)-1-i] = comp[c]
	}
	return out
}

func writeFASTA(path string, names []string, seqs [][]byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for i, n := range names {
		fmt.Fprintf(w, ">%s\n", n)
		for s := 0; s < len(seqs[i]); s += 60 {
			w.Write(seqs[i][s:min(len(seqs[i]), s+60)])
			w.WriteByte('\n')
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return f.Close()
}

func genGenome(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	nc, L := p.Int("chroms", 2), p.Int("chrom_length", 20000)
	if L < 2000 {
		return nil, fmt.Errorf("chrom_length must be >= 2000")
	}
	prefix := p.String("chr_prefix", "chr")
	names := make([]string, nc)
	refs := make([][]byte, nc)
	for c := range refs {
		names[c] = fmt.Sprintf("%s%d", prefix, c+1)
		refs[c] = randSeq(r, L, p.Float("gc", 0.42))
	}
	// plant variants, at least 25 bp apart and away from the ends
	snpRate, indelRate := p.Float("snp_rate", 0.002), p.Float("indel_rate", 0.0004)
	maxIndel := p.Int("max_indel", 4)
	homFrac := p.Float("hom_fraction", 0.35)
	var vars []variant
	for c := 0; c < nc; c++ {
		ref := refs[c]
		last := -100
		for i := 150; i < L-150; i++ {
			if i-last < 25 {
				continue
			}
			u := r.Float64()
			v := variant{chrom: c, pos: i, hom: r.Float64() < homFrac, hap: r.IntN(2)}
			switch {
			case u < snpRate:
				alts := []byte{}
				for _, b := range []byte("ACGT") {
					if b != ref[i] {
						alts = append(alts, b)
					}
				}
				v.ref, v.alt = string(ref[i]), string(alts[r.IntN(3)])
			case u < snpRate+indelRate:
				k := 1 + r.IntN(maxIndel)
				if r.IntN(2) == 0 { // deletion of ref[i+1 .. i+k]
					del := ref[i+1 : i+1+k]
					if ref[i] == del[k-1] || del[0] == ref[i+1+k] {
						continue // would be ambiguous (left/right shiftable)
					}
					v.ref, v.alt = string(ref[i:i+1+k]), string(ref[i])
				} else {
					ins := randSeq(r, k, 0.5)
					if ins[k-1] == ref[i] || ins[0] == ref[i+1] {
						continue
					}
					v.ref, v.alt = string(ref[i]), string(ref[i])+string(ins)
				}
			default:
				continue
			}
			vars = append(vars, v)
			last = i + len(v.ref)
		}
	}
	// haplotypes with a map from haplotype base to reference position (-1 = inserted)
	type hap struct {
		seq []byte
		pos []int
	}
	haps := make([][2]hap, nc)
	byPos := map[[2]int]variant{}
	for _, v := range vars {
		byPos[[2]int{v.chrom, v.pos}] = v
	}
	for c := 0; c < nc; c++ {
		for h := 0; h < 2; h++ {
			var hs hap
			ref := refs[c]
			for i := 0; i < L; i++ {
				v, ok := byPos[[2]int{c, i}]
				if !ok || !(v.hom || v.hap == h) {
					hs.seq = append(hs.seq, ref[i])
					hs.pos = append(hs.pos, i)
					continue
				}
				switch {
				case len(v.ref) == 1 && len(v.alt) == 1:
					hs.seq = append(hs.seq, v.alt[0])
					hs.pos = append(hs.pos, i)
				case len(v.ref) > len(v.alt): // deletion
					hs.seq = append(hs.seq, ref[i])
					hs.pos = append(hs.pos, i)
					i += len(v.ref) - 1
				default: // insertion
					hs.seq = append(hs.seq, ref[i])
					hs.pos = append(hs.pos, i)
					for _, b := range []byte(v.alt[1:]) {
						hs.seq = append(hs.seq, b)
						hs.pos = append(hs.pos, -1)
					}
				}
			}
			haps[c][h] = hs
		}
	}
	// reads
	rl := p.Int("read_length", 100)
	fm, fsd := p.Float("fragment_mean", 300), p.Float("fragment_sd", 30)
	errRate := p.Float("error_rate", 0.001)
	pairs := int(p.Float("coverage", 30) * float64(L*nc) / float64(2*rl))
	rg := p.Bool("read_groups", true)
	type rec struct {
		chrom, pos int
		line       string
	}
	var recs []rec
	// align a haplotype segment: returns 1-based POS and CIGAR
	align := func(hs hap, a, b int) (int, string) {
		var ops []byte
		var lens []int
		push := func(op byte, n int) {
			if len(ops) > 0 && ops[len(ops)-1] == op {
				lens[len(lens)-1] += n
				return
			}
			ops, lens = append(ops, op), append(lens, n)
		}
		first, prev := -1, -1
		for k := a; k < b; k++ {
			rp := hs.pos[k]
			if rp < 0 {
				push('I', 1)
				continue
			}
			if prev >= 0 && rp > prev+1 {
				push('D', rp-prev-1)
			}
			if first < 0 {
				first = rp
			}
			push('M', 1)
			prev = rp
		}
		if len(ops) > 0 && ops[0] == 'I' {
			ops[0] = 'S'
		}
		if len(ops) > 0 && ops[len(ops)-1] == 'I' {
			ops[len(ops)-1] = 'S'
		}
		var sb strings.Builder
		for i := range ops {
			sb.WriteString(strconv.Itoa(lens[i]))
			sb.WriteByte(ops[i])
		}
		return first + 1, sb.String()
	}
	refEnd := func(pos int, cigar string) int { // 1-based inclusive end
		n, end := 0, pos-1
		for _, ch := range cigar {
			if ch >= '0' && ch <= '9' {
				n = n*10 + int(ch-'0')
				continue
			}
			if ch == 'M' || ch == 'D' {
				end += n
			}
			n = 0
		}
		return end
	}
	errBases := 0
	type mate struct {
		pos        int
		cigar, seq string
		qual       string
		end        int
		rev        bool
	}
	dupFrac := p.Float("duplicate_fraction", 0)
	var fq1, fq2 []string
	readsT := sdk.NewTable("reads", "id", "chrom", "pos", "duplicate")
	dupKeys := map[string]int{}
	planted := 0
	emitPair := func(name string, c int, ms [2]mate, reverseFirst bool, isDup bool) {
		tlen := ms[1].end - ms[0].pos + 1
		var fq [2]string
		for k := 0; k < 2; k++ {
			m, o := ms[k], ms[1-k]
			flag := 0x1 | 0x2
			if m.rev {
				flag |= 0x10
			} else {
				flag |= 0x20
			}
			isFirst := (k == 0) != reverseFirst
			mateNo := 2
			if isFirst {
				flag |= 0x40
				mateNo = 1
			} else {
				flag |= 0x80
			}
			t := tlen
			if k == 1 {
				t = -tlen
			}
			line := fmt.Sprintf("%s\t%d\t%s\t%d\t60\t%s\t=\t%d\t%d\t%s\t%s", name, flag, names[c], m.pos, m.cigar, o.pos, t, m.seq, m.qual)
			if rg {
				line += "\tRG:Z:rg1"
			}
			recs = append(recs, rec{c, m.pos, line})
			// FASTQ holds the read as sequenced (reverse mates reverse-complemented)
			seq, qual := m.seq, m.qual
			if m.rev {
				seq = string(revcomp([]byte(m.seq)))
				qb := []byte(qual)
				for a, b := 0, len(qb)-1; a < b; a, b = a+1, b-1 {
					qb[a], qb[b] = qb[b], qb[a]
				}
				qual = string(qb)
			}
			fq[mateNo-1] = fmt.Sprintf("@%s\n%s\n+\n%s", name, seq, qual)
			d := "0"
			if isDup {
				d = "1"
			}
			readsT.AddRow(fmt.Sprintf("%s/%d", name, mateNo), names[c], strconv.Itoa(m.pos), d)
		}
		fq1, fq2 = append(fq1, fq[0]), append(fq2, fq[1])
		// Picard-style duplicate key: both 5' ends (all pairs are FR, and
		// Picard folds F1R2/F2R1 together)
		dupKeys[fmt.Sprintf("%d:%d:%d", c, ms[0].pos, ms[1].end)]++
	}
	for i := 0; i < pairs; i++ {
		c := r.IntN(nc)
		hs := haps[c][r.IntN(2)]
		frag := int(math.Round(r.Normal(fm, fsd)))
		frag = max(rl+20, min(frag, len(hs.seq)-1))
		start := r.IntN(len(hs.seq) - frag)
		segs := [2][2]int{{start, start + rl}, {start + frag - rl, start + frag}}
		reverseFirst := r.IntN(2) == 1 // which mate is read 1
		var ms [2]mate
		for k, sg := range segs {
			pos, cigar := align(hs, sg[0], sg[1])
			seq := append([]byte(nil), hs.seq[sg[0]:sg[1]]...)
			qual := make([]byte, len(seq))
			for j := range seq {
				qual[j] = byte(33 + 30 + r.IntN(11))
				if r.Float64() < errRate {
					seq[j] = "ACGT"[(strings.IndexByte("ACGT", seq[j])+1+r.IntN(3))%4]
					qual[j] = byte(33 + 12)
					errBases++
				}
			}
			ms[k] = mate{pos: pos, cigar: cigar, seq: string(seq), qual: string(qual), end: refEnd(pos, cigar), rev: k == 1}
		}
		name := fmt.Sprintf("pair%07d", i+1)
		emitPair(name, c, ms, reverseFirst, false)
		// planted PCR duplicates: exact copies of the fragment (RNG only used
		// when enabled, so other datasets stay identical)
		if dupFrac > 0 && r.Float64() < dupFrac {
			planted++
			emitPair(name+"d", c, ms, reverseFirst, true)
		}
	}
	dupPairs := 0
	for _, n := range dupKeys {
		dupPairs += n - 1
	}
	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].chrom != recs[j].chrom {
			return recs[i].chrom < recs[j].chrom
		}
		return recs[i].pos < recs[j].pos
	})
	sam := []string{"@HD\tVN:1.6\tSO:coordinate"}
	for c, n := range names {
		sam = append(sam, fmt.Sprintf("@SQ\tSN:%s\tLN:%d", n, len(refs[c])))
	}
	sample := p.String("sample", "sample1")
	if rg {
		sam = append(sam, fmt.Sprintf("@RG\tID:rg1\tSM:%s\tLB:lib1\tPL:ILLUMINA\tPU:unit1", sample))
	}
	sam = append(sam, "@PG\tID:bioaudit\tPN:bioaudit-mockdata")
	for _, rc := range recs {
		sam = append(sam, rc.line)
	}
	files := map[string]string{
		"reference": filepath.Join(ctx.OutDir, "reference.fa"),
		"reads":     filepath.Join(ctx.OutDir, "reads.sam"),
		"truth_vcf": filepath.Join(ctx.OutDir, "truth.vcf"),
		"intervals": filepath.Join(ctx.OutDir, "targets.interval_list"),
		"targets":   filepath.Join(ctx.OutDir, "targets.bed"),
		"reads_1":   filepath.Join(ctx.OutDir, "reads_1.fq"),
		"reads_2":   filepath.Join(ctx.OutDir, "reads_2.fq"),
	}
	if err := writeLines(files["reads_1"], fq1); err != nil {
		return nil, err
	}
	if err := writeLines(files["reads_2"], fq2); err != nil {
		return nil, err
	}
	if err := writeFASTA(files["reference"], names, refs); err != nil {
		return nil, err
	}
	if err := writeLines(files["reads"], sam); err != nil {
		return nil, err
	}
	// truth VCF + table
	sort.Slice(vars, func(i, j int) bool {
		if vars[i].chrom != vars[j].chrom {
			return vars[i].chrom < vars[j].chrom
		}
		return vars[i].pos < vars[j].pos
	})
	vcf := []string{"##fileformat=VCFv4.2", "##source=bioaudit genome.variants"}
	for c, n := range names {
		vcf = append(vcf, fmt.Sprintf("##contig=<ID=%s,length=%d>", n, len(refs[c])))
	}
	vcf = append(vcf, `##FORMAT=<ID=GT,Number=1,Type=String,Description="Genotype">`,
		"#CHROM\tPOS\tID\tREF\tALT\tQUAL\tFILTER\tINFO\tFORMAT\t"+sample)
	truth := sdk.NewTable("variants", "id", "chrom", "pos", "ref", "alt", "vtype", "gt", "gt_class")
	sc := map[string]float64{"n_variants": float64(len(vars)), "n_snps": 0, "n_indels": 0, "n_het": 0, "n_hom": 0,
		"n_pairs": float64(pairs), "n_reads": float64(2 * pairs), "error_bases": float64(errBases)}
	for _, v := range vars {
		gt, cls := "0/1", "het"
		if v.hom {
			gt, cls = "1/1", "hom_alt"
			sc["n_hom"]++
		} else {
			sc["n_het"]++
		}
		if v.vtype() == "snp" {
			sc["n_snps"]++
		} else {
			sc["n_indels"]++
		}
		vcf = append(vcf, fmt.Sprintf("%s\t%d\t.\t%s\t%s\t.\tPASS\t.\tGT\t%s", names[v.chrom], v.pos+1, v.ref, v.alt, gt))
		id := fmt.Sprintf("%s:%d:%s:%s", names[v.chrom], v.pos+1, v.ref, v.alt)
		truth.AddRow(id, names[v.chrom], strconv.Itoa(v.pos+1), v.ref, v.alt, v.vtype(), gt, cls)
	}
	if err := writeLines(files["truth_vcf"], vcf); err != nil {
		return nil, err
	}
	il := []string{"@HD\tVN:1.6"}
	var bed []string
	for c, n := range names {
		il = append(il, fmt.Sprintf("@SQ\tSN:%s\tLN:%d", n, len(refs[c])))
	}
	for _, n := range names {
		il = append(il, fmt.Sprintf("%s\t%d\t%d\t+\ttarget_%s", n, 101, L-100, n))
		bed = append(bed, fmt.Sprintf("%s\t%d\t%d", n, 100, L-100))
	}
	if err := writeLines(files["intervals"], il); err != nil {
		return nil, err
	}
	if err := writeLines(files["targets"], bed); err != nil {
		return nil, err
	}
	sc["mean_coverage"] = float64(2*pairs*rl) / float64(L*nc)
	sc["planted_duplicate_pairs"] = float64(planted)
	sc["duplicate_pairs"] = float64(dupPairs) // planted + coincidental, by Picard's definition
	sc["duplicate_reads"] = float64(2 * dupPairs)
	sc["total_pairs"] = float64(pairs + planted)
	sc["genome_length"] = float64(L * nc)
	return &sdk.GenResult{Files: files, Truth: truth, TruthKey: "id", Scalars: sc,
		Tables: map[string]sdk.TruthTable{"reads": {Table: readsT, Key: "id"}}}, nil
}

// fastaIndex copies a FASTA and writes .fai and .dict next to the copy.
func fastaIndex(ctx *sdk.AdapterContext) (string, error) {
	base := filepath.Base(ctx.Path)
	dst := filepath.Join(ctx.Dir, base)
	in, err := os.Open(ctx.Path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return "", err
	}
	out.Close()
	data, err := os.ReadFile(dst)
	if err != nil {
		return "", err
	}
	type entry struct {
		name                     string
		length, offset, lb, lw   int
		h                        []byte
		lastShort, irregular, md bool
	}
	var es []entry
	var cur *entry
	var hasher = md5.New()
	flush := func() {
		if cur != nil {
			cur.h = hasher.Sum(nil)
			es = append(es, *cur)
		}
	}
	off := 0
	for len(data) > 0 {
		nl := strings.IndexByte(string(data), '\n')
		line := data
		next := len(data)
		if nl >= 0 {
			line, next = data[:nl], nl+1
		}
		width := next // bytes including newline
		text := strings.TrimRight(string(line), "\r")
		if strings.HasPrefix(text, ">") {
			flush()
			name := strings.Fields(text[1:])
			if len(name) == 0 {
				return "", fmt.Errorf("FASTA header without a name at byte %d", off)
			}
			cur = &entry{name: name[0], offset: off + next}
			hasher = md5.New()
		} else if cur != nil && len(text) > 0 {
			if cur.lb == 0 {
				cur.lb, cur.lw = len(text), width
			} else if cur.lastShort || len(text) > cur.lb {
				return "", fmt.Errorf("sequence %s has irregular line lengths (cannot be faidx-indexed)", cur.name)
			} else if len(text) < cur.lb {
				cur.lastShort = true
			}
			cur.length += len(text)
			hasher.Write([]byte(strings.ToUpper(text)))
		}
		off += next
		data = data[next:]
	}
	flush()
	var fai, dict strings.Builder
	dict.WriteString("@HD\tVN:1.6\n")
	abs, _ := filepath.Abs(dst)
	for _, e := range es {
		fmt.Fprintf(&fai, "%s\t%d\t%d\t%d\t%d\n", e.name, e.length, e.offset, e.lb, e.lw)
		fmt.Fprintf(&dict, "@SQ\tSN:%s\tLN:%d\tM5:%s\tUR:file:%s\n", e.name, e.length, hex.EncodeToString(e.h), abs)
	}
	if err := os.WriteFile(dst+".fai", []byte(fai.String()), 0o644); err != nil {
		return "", err
	}
	dictPath := strings.TrimSuffix(dst, filepath.Ext(dst)) + ".dict"
	if strings.HasSuffix(dst, ".gz") {
		return "", fmt.Errorf("fasta_index needs an uncompressed FASTA")
	}
	if err := os.WriteFile(dictPath, []byte(dict.String()), 0o644); err != nil {
		return "", err
	}
	return dst, nil
}
