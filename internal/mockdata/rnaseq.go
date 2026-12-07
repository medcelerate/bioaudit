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
		Name: "rnaseq.transcriptome",
		Doc: "Spliced RNA-seq dataset: genome FASTA with multi-exon genes on both strands (canonical GT-AG " +
			"introns), a GTF annotation, and paired-end FASTQs sampled from transcripts with known expression " +
			"and library strandedness. Truth tables: genes (true read-pair count per gene, main table), " +
			"junctions (chrom:start-end, 1-based intron coordinates as in STAR SJ.out.tab, with spanning read count) " +
			"reads (true chrom and leftmost genomic position of every read, keyed name/1, name/2) and transcripts " +
			"(true read-pair count per transcript). Also writes the transcriptome FASTA and a truth alignment SAM " +
			"(spliced CIGARs) so counting tools can be audited without an aligner.",
		Outputs: []string{"reference", "annotation", "reads_1", "reads_2", "transcriptome", "alignments"},
		Params: []sdk.ParamDoc{
			{Name: "chroms", Default: "2"}, {Name: "genes_per_chrom", Default: "12"},
			{Name: "exons_min", Default: "2"}, {Name: "exons_max", Default: "6"},
			{Name: "exon_min", Default: "80"}, {Name: "exon_max", Default: "300"},
			{Name: "intron_min", Default: "100"}, {Name: "intron_max", Default: "1500"},
			{Name: "intergenic_min", Default: "400"}, {Name: "intergenic_max", Default: "1500"},
			{Name: "pairs", Default: "20000"}, {Name: "read_length", Default: "75"},
			{Name: "fragment_mean", Default: "200"}, {Name: "fragment_sd", Default: "25"},
			{Name: "strandedness", Default: "reverse", Doc: "reverse (dUTP: read 1 antisense) | forward | unstranded"},
			{Name: "expression_sd", Default: "1.2", Doc: "log-normal SD of per-gene expression"},
			{Name: "silent_fraction", Default: "0.1", Doc: "fraction of genes with no expression"},
			{Name: "error_rate", Default: "0.001"}, {Name: "chr_prefix", Default: "chr"},
			{Name: "isoform_fraction", Default: "0", Doc: "fraction of genes (>= 3 exons) given an exon-skipping second isoform"},
			{Name: "seed", Default: "1"},
		},
		Fn: genRNAseq,
	})
}

type exon struct{ start, end int } // 0-based, end exclusive (genomic)

type gene struct {
	id     string // gene id
	txID   string // transcript id
	iso    []*gene
	parent *gene
	chrom  int
	strand byte
	exons  []exon
	tx     []byte // transcript sequence, 5'->3'
	weight float64
	count  int
}

// txToGenome returns genomic blocks (0-based, end exclusive, ascending) for
// a transcript interval [a, b).
func (g *gene) txToGenome(a, b int) []exon {
	n := len(g.tx)
	if g.strand == '-' {
		a, b = n-b, n-a
	}
	var out []exon
	off := 0
	for _, e := range g.exons {
		l := e.end - e.start
		lo, hi := max(a, off), min(b, off+l)
		if lo < hi {
			out = append(out, exon{e.start + lo - off, e.start + hi - off})
		}
		off += l
	}
	return out
}

func genRNAseq(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	nc, gpc := p.Int("chroms", 2), p.Int("genes_per_chrom", 12)
	rl := p.Int("read_length", 75)
	fm, fsd := p.Float("fragment_mean", 200), p.Float("fragment_sd", 25)
	rint := func(lo, hi int) int { return lo + r.IntN(max(1, hi-lo+1)) }
	prefix := p.String("chr_prefix", "chr")
	names := make([]string, nc)
	seqs := make([][]byte, nc)
	var genes []*gene
	gid := 0
	for c := 0; c < nc; c++ {
		names[c] = fmt.Sprintf("%s%d", prefix, c+1)
		var seq []byte
		seq = append(seq, randSeq(r, rint(p.Int("intergenic_min", 400), p.Int("intergenic_max", 1500)), 0.4)...)
		for k := 0; k < gpc; k++ {
			gid++
			g := &gene{id: fmt.Sprintf("GENE%04d", gid), chrom: c, strand: "+-"[r.IntN(2)]}
			nEx := rint(p.Int("exons_min", 2), p.Int("exons_max", 6))
			for {
				g.exons = g.exons[:0]
				total := 0
				lens := make([]int, nEx)
				for e := range lens {
					lens[e] = rint(p.Int("exon_min", 80), p.Int("exon_max", 300))
					total += lens[e]
				}
				if total >= int(fm+4*fsd) {
					for e, l := range lens {
						st := len(seq)
						seq = append(seq, randSeq(r, l, 0.5)...)
						g.exons = append(g.exons, exon{st, len(seq)})
						if e < nEx-1 { // canonical intron: GT...AG on the gene strand
							il := rint(p.Int("intron_min", 100), p.Int("intron_max", 1500))
							in := randSeq(r, il, 0.38)
							if g.strand == '+' {
								in[0], in[1], in[il-2], in[il-1] = 'G', 'T', 'A', 'G'
							} else {
								in[0], in[1], in[il-2], in[il-1] = 'C', 'T', 'A', 'C'
							}
							seq = append(seq, in...)
						}
					}
					break
				}
				nEx++ // too short for fragments: add an exon
			}
			for _, e := range g.exons {
				g.tx = append(g.tx, seq[e.start:e.end]...)
			}
			if g.strand == '-' {
				g.tx = revcomp(g.tx)
			}
			genes = append(genes, g)
			seq = append(seq, randSeq(r, rint(p.Int("intergenic_min", 400), p.Int("intergenic_max", 1500)), 0.4)...)
		}
		seqs[c] = seq
	}
	// expression
	silent := p.Float("silent_fraction", 0.1)
	total := 0.0
	for _, g := range genes {
		if r.Float64() >= silent {
			g.weight = math.Exp(r.Normal(0, p.Float("expression_sd", 1.2))) * float64(len(g.tx))
		}
		total += g.weight
	}
	for _, g := range genes {
		g.txID = g.id + ".t1"
	}
	// alternative isoforms (exon skipping); RNG used only when enabled so
	// default datasets are unchanged
	units := append([]*gene(nil), genes...)
	if isoFrac := p.Float("isoform_fraction", 0); isoFrac > 0 {
		total = 0
		for _, g := range genes {
			if len(g.exons) >= 3 && r.Float64() < isoFrac {
				skip := 1 + r.IntN(len(g.exons)-2)
				iso := &gene{id: g.id, txID: g.id + ".t2", chrom: g.chrom, strand: g.strand, parent: g}
				for e, ex := range g.exons {
					if e != skip {
						iso.exons = append(iso.exons, ex)
						iso.tx = append(iso.tx, seqs[g.chrom][ex.start:ex.end]...)
					}
				}
				if g.strand == '-' {
					iso.tx = revcomp(iso.tx)
				}
				if len(iso.tx) >= int(fm+4*fsd) {
					expr := g.weight / float64(len(g.tx))
					f := 0.2 + 0.6*r.Float64()
					g.weight = expr * (1 - f) * float64(len(g.tx))
					iso.weight = expr * f * float64(len(iso.tx))
					g.iso = append(g.iso, iso)
					units = append(units, iso)
				}
			}
		}
		for _, u := range units {
			total += u.weight
		}
	}
	cum := make([]float64, len(units))
	acc := 0.0
	for i, g := range units {
		acc += g.weight / total
		cum[i] = acc
	}
	files := map[string]string{
		"reference":     filepath.Join(ctx.OutDir, "genome.fa"),
		"annotation":    filepath.Join(ctx.OutDir, "annotation.gtf"),
		"reads_1":       filepath.Join(ctx.OutDir, "reads_1.fq"),
		"reads_2":       filepath.Join(ctx.OutDir, "reads_2.fq"),
		"transcriptome": filepath.Join(ctx.OutDir, "transcripts.fa"),
		"alignments":    filepath.Join(ctx.OutDir, "truth_alignments.sam"),
	}
	type samRec struct {
		chrom, pos int
		line       string
	}
	var sam []samRec
	f1, err := os.Create(files["reads_1"])
	if err != nil {
		return nil, err
	}
	f2, err := os.Create(files["reads_2"])
	if err != nil {
		return nil, err
	}
	w1, w2 := bufio.NewWriter(f1), bufio.NewWriter(f2)
	readsT := sdk.NewTable("reads", "id", "chrom", "pos", "gene", "spliced", "transcript")
	junc := map[string]int{}
	strandMode := p.String("strandedness", "reverse")
	errRate := p.Float("error_rate", 0.001)
	pairs := p.Int("pairs", 20000)
	emit := func(w *bufio.Writer, name string, s []byte) []byte {
		q := make([]byte, len(s))
		for i := range s {
			q[i] = byte(33 + 32 + r.IntN(9))
			if r.Float64() < errRate {
				s[i] = "ACGT"[(indexByte("ACGT", s[i])+1+r.IntN(3))%4]
				q[i] = byte(33 + 12)
			}
		}
		fmt.Fprintf(w, "@%s\n%s\n+\n%s\n", name, s, q)
		return q
	}
	spliced := 0
	for i := 0; i < pairs; i++ {
		u := r.Float64()
		gi := sort.SearchFloat64s(cum, u)
		if gi >= len(units) {
			gi = len(units) - 1
		}
		g := units[gi]
		g.count++
		n := len(g.tx)
		frag := max(rl+10, min(n, int(math.Round(r.Normal(fm, fsd)))))
		st := r.IntN(n - frag + 1)
		sense := [2]int{st, st + rl}              // transcript coords
		anti := [2]int{st + frag - rl, st + frag} // read from the other end
		senseSeq := append([]byte(nil), g.tx[sense[0]:sense[1]]...)
		antiSeq := revcomp(g.tx[anti[0]:anti[1]])
		r1, r2 := antiSeq, senseSeq
		r1iv, r2iv := anti, sense
		r1Sense := false
		switch strandMode {
		case "forward":
			r1, r2, r1iv, r2iv, r1Sense = senseSeq, antiSeq, sense, anti, true
		case "unstranded":
			if r.IntN(2) == 0 {
				r1, r2, r1iv, r2iv, r1Sense = senseSeq, antiSeq, sense, anti, true
			}
		}
		name := fmt.Sprintf("p%07d", i+1)
		q1 := emit(w1, name, r1)
		q2 := emit(w2, name, r2)
		// truth alignments: genome-forward SEQ, spliced CIGAR (N), mate info
		type aln struct {
			pos, end int
			cigar    string
			seq, q   []byte
			rev      bool
		}
		var al [2]aln
		for k, iv := range [2][2]int{r1iv, r2iv} {
			blocks := g.txToGenome(iv[0], iv[1])
			var cig strings.Builder
			for b, bl := range blocks {
				if b > 0 {
					fmt.Fprintf(&cig, "%dN", bl.start-blocks[b-1].end)
				}
				fmt.Fprintf(&cig, "%dM", bl.end-bl.start)
			}
			isSense := (k == 0) == r1Sense
			fwd := (g.strand == '+') == isSense
			seq, q := r1, q1
			if k == 1 {
				seq, q = r2, q2
			}
			seq, q = append([]byte(nil), seq...), append([]byte(nil), q...)
			if !fwd {
				seq = revcomp(seq)
				for a, b := 0, len(q)-1; a < b; a, b = a+1, b-1 {
					q[a], q[b] = q[b], q[a]
				}
			}
			al[k] = aln{blocks[0].start + 1, blocks[len(blocks)-1].end, cig.String(), seq, q, !fwd}
		}
		left, right := min(al[0].pos, al[1].pos), max(al[0].end, al[1].end)
		for k := 0; k < 2; k++ {
			m, o := al[k], al[1-k]
			flag := 0x1 | 0x2 | 0x40<<k
			if m.rev {
				flag |= 0x10
			}
			if o.rev {
				flag |= 0x20
			}
			tlen := right - left + 1
			if m.pos != left || (m.pos == o.pos && k == 1) {
				tlen = -tlen
			}
			xs := "+"
			if g.strand == '-' {
				xs = "-"
			}
			sam = append(sam, samRec{g.chrom, m.pos, fmt.Sprintf("%s\t%d\t%s\t%d\t255\t%s\t=\t%d\t%d\t%s\t%s\tNH:i:1\tXS:A:%s",
				name, flag, names[g.chrom], m.pos, m.cigar, o.pos, tlen, m.seq, m.q, xs)})
		}
		for k, iv := range [2][2]int{r1iv, r2iv} {
			blocks := g.txToGenome(iv[0], iv[1])
			sp := "0"
			if len(blocks) > 1 {
				sp = "1"
				spliced++
			}
			for b := 1; b < len(blocks); b++ {
				// 1-based intron start/end as in STAR SJ.out.tab
				junc[fmt.Sprintf("%s:%d-%d", names[g.chrom], blocks[b-1].end+1, blocks[b].start)]++
			}
			readsT.AddRow(fmt.Sprintf("%s/%d", name, k+1), names[g.chrom], strconv.Itoa(blocks[0].start+1), g.id, sp, g.txID)
		}
	}
	for _, w := range []*bufio.Writer{w1, w2} {
		if err := w.Flush(); err != nil {
			return nil, err
		}
	}
	f1.Close()
	f2.Close()
	if err := writeFASTA(files["reference"], names, seqs); err != nil {
		return nil, err
	}
	var gtf []string
	genesT := sdk.NewTable("genes", "gene", "chrom", "strand", "tx_length", "n_exons", "true_count", "expressed")
	juncT := sdk.NewTable("junctions", "id", "chrom", "start", "end", "strand", "gene", "reads")
	txT := sdk.NewTable("transcripts", "id", "gene", "length", "true_count", "expressed")
	var txNames []string
	var txSeqs [][]byte
	for _, g := range genes {
		chrom := names[g.chrom]
		gs, ge := g.exons[0].start+1, g.exons[len(g.exons)-1].end
		attr := fmt.Sprintf(`gene_id "%s"; gene_name "%s";`, g.id, g.id)
		gtf = append(gtf, fmt.Sprintf("%s\tbioaudit\tgene\t%d\t%d\t.\t%c\t.\t%s", chrom, gs, ge, g.strand, attr))
		count := 0
		seen := map[string]bool{}
		for _, t := range append([]*gene{g}, g.iso...) {
			tattr := fmt.Sprintf(`gene_id "%s"; transcript_id "%s"; gene_name "%s";`, g.id, t.txID, g.id)
			gtf = append(gtf, fmt.Sprintf("%s\tbioaudit\ttranscript\t%d\t%d\t.\t%c\t.\t%s", chrom, gs, ge, g.strand, tattr))
			for e, ex := range t.exons {
				gtf = append(gtf, fmt.Sprintf("%s\tbioaudit\texon\t%d\t%d\t.\t%c\t.\t%s exon_number \"%d\";", chrom, ex.start+1, ex.end, g.strand, tattr, e+1))
				if e > 0 {
					id := fmt.Sprintf("%s:%d-%d", chrom, t.exons[e-1].end+1, ex.start)
					if seen[id] {
						continue
					}
					seen[id] = true
					st := "1"
					if g.strand == '-' {
						st = "2"
					}
					juncT.AddRow(id, chrom, strconv.Itoa(t.exons[e-1].end+1), strconv.Itoa(ex.start), st, g.id, strconv.Itoa(junc[id]))
				}
			}
			count += t.count
			ex := "0"
			if t.weight > 0 {
				ex = "1"
			}
			txT.AddRow(t.txID, g.id, strconv.Itoa(len(t.tx)), strconv.Itoa(t.count), ex)
			txNames, txSeqs = append(txNames, t.txID), append(txSeqs, t.tx)
		}
		expressed := "0"
		if count > 0 || g.weight > 0 {
			expressed = "1"
		}
		genesT.AddRow(g.id, chrom, string(g.strand), strconv.Itoa(len(g.tx)), strconv.Itoa(len(g.exons)), strconv.Itoa(count), expressed)
	}
	if err := writeFASTA(files["transcriptome"], txNames, txSeqs); err != nil {
		return nil, err
	}
	sort.SliceStable(sam, func(i, j int) bool {
		if sam[i].chrom != sam[j].chrom {
			return sam[i].chrom < sam[j].chrom
		}
		return sam[i].pos < sam[j].pos
	})
	samLines := []string{"@HD\tVN:1.6\tSO:coordinate"}
	for c, n := range names {
		samLines = append(samLines, fmt.Sprintf("@SQ\tSN:%s\tLN:%d", n, len(seqs[c])))
	}
	samLines = append(samLines, "@PG\tID:bioaudit\tPN:bioaudit-mockdata")
	for _, rc := range sam {
		samLines = append(samLines, rc.line)
	}
	if err := writeLines(files["alignments"], samLines); err != nil {
		return nil, err
	}
	if err := writeLines(files["annotation"], gtf); err != nil {
		return nil, err
	}
	genomeLen := 0
	for _, s := range seqs {
		genomeLen += len(s)
	}
	return &sdk.GenResult{
		Files: files, Truth: genesT, TruthKey: "gene",
		Tables: map[string]sdk.TruthTable{"junctions": {Table: juncT, Key: "id"}, "reads": {Table: readsT, Key: "id"},
			"transcripts": {Table: txT, Key: "id"}},
		Scalars: map[string]float64{"n_pairs": float64(pairs), "n_reads": float64(2 * pairs), "n_genes": float64(len(genes)),
			"n_junctions": float64(juncT.Len()), "n_spliced_reads": float64(spliced), "genome_length": float64(genomeLen),
			// STAR needs --genomeSAindexNbases min(14, log2(genome)/2 - 1)
			"star_sa_index_nbases": math.Min(14, math.Floor(math.Log2(float64(genomeLen))/2-1))},
	}, nil
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return 0
}
