// Package mockdata provides built-in generators of realistic mock
// bioinformatics datasets with known ground truth, and transforms used for
// metamorphic and negative testing. All randomness is seeded.
package mockdata

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

// Gene symbols that spreadsheet software silently turns into dates or
// numbers (Zeeberg et al. 2004; Ziemann et al. 2016).
var excelTrapGenes = []string{
	"SEPT1", "SEPT2", "SEPT4", "SEPT7", "SEPT9", "MARCH1", "MARCH2", "MARCH5",
	"DEC1", "OCT4", "SEP15", "APR3", "NOV", "MAR1", "1-Dec", "2310009E13",
}

func init() {
	sdk.RegisterGenerator(sdk.GeneratorInfo{
		Name: "counts.negbinom",
		Doc: "RNA-seq count matrix (genes x samples) drawn from a negative binomial " +
			"model with planted differential expression between two groups, optional " +
			"single-sample outlier spikes (the scenario that triggers Cook's-distance " +
			"replacement in DESeq2) and zero inflation. Truth: per-gene true_log2fc, is_de, " +
			"spiked, base_mean, dispersion.",
		Outputs: []string{"counts", "metadata"},
		Params: []sdk.ParamDoc{
			{Name: "genes", Default: "1000", Doc: "number of genes"},
			{Name: "samples_per_group", Default: "4", Doc: "replicates per group (DESeq2 replaces Cook's outliers when >= 7)"},
			{Name: "group_b_samples", Default: "", Doc: "replicates in group B if unbalanced"},
			{Name: "de_fraction", Default: "0.1", Doc: "fraction of genes with a true effect"},
			{Name: "lfc_sd", Default: "1.5", Doc: "SD of true log2 fold changes"},
			{Name: "min_abs_lfc", Default: "0", Doc: "minimum |log2FC| for DE genes"},
			{Name: "mean_log", Default: "5", Doc: "mean of log base expression"},
			{Name: "sd_log", Default: "1.5", Doc: "SD of log base expression"},
			{Name: "dispersion_asymptote", Default: "0.05", Doc: "asymptotic dispersion"},
			{Name: "dispersion_extra", Default: "1", Doc: "extra-Poisson term: disp = asymptote + extra/mean"},
			{Name: "dispersion_sd", Default: "0.3", Doc: "log-normal scatter around the dispersion trend"},
			{Name: "size_factor_sd", Default: "0.2", Doc: "log-normal SD of library size factors"},
			{Name: "spikes", Default: "0", Doc: "number of genes given a single-sample outlier"},
			{Name: "spike_fold_min", Default: "20", Doc: "minimum outlier multiplier"},
			{Name: "spike_fold_max", Default: "60", Doc: "maximum outlier multiplier"},
			{Name: "zero_inflation", Default: "0", Doc: "probability a count is dropped to 0"},
			{Name: "gene_ids", Default: "plain", Doc: "plain | ensembl_versioned | excel_traps"},
			{Name: "condition_column", Default: "condition", Doc: "metadata column name"},
			{Name: "levels", Default: "[A, B]", Doc: "reference and treatment level names"},
			{Name: "seed", Default: "1", Doc: "random seed"},
		},
		Fn: genCounts,
	})
}

func genCounts(ctx *sdk.GenContext) (*sdk.GenResult, error) {
	p := ctx.Params
	r := stats.NewRNG(ctx.Seed)
	G := p.Int("genes", 1000)
	nA := p.Int("samples_per_group", 4)
	nB := p.Int("group_b_samples", nA)
	N := nA + nB
	if G < 1 || nA < 1 || nB < 1 {
		return nil, fmt.Errorf("genes and samples must be positive")
	}
	levels := p.Strings("levels")
	if len(levels) != 2 {
		levels = []string{"A", "B"}
	}
	condCol := p.String("condition_column", "condition")

	ids := geneIDs(p.String("gene_ids", "plain"), G, r)
	base := make([]float64, G)
	disp := make([]float64, G)
	lfc := make([]float64, G)
	isDE := make([]bool, G)
	for g := 0; g < G; g++ {
		base[g] = math.Exp(r.Normal(p.Float("mean_log", 5), p.Float("sd_log", 1.5)))
		trend := p.Float("dispersion_asymptote", 0.05) + p.Float("dispersion_extra", 1)/math.Max(base[g], 0.5)
		disp[g] = trend * math.Exp(r.Normal(0, p.Float("dispersion_sd", 0.3)))
	}
	nDE := int(math.Round(p.Float("de_fraction", 0.1) * float64(G)))
	minAbs := p.Float("min_abs_lfc", 0)
	for _, g := range r.Choose(G, nDE) {
		isDE[g] = true
		for {
			lfc[g] = r.Normal(0, p.Float("lfc_sd", 1.5))
			if math.Abs(lfc[g]) >= minAbs && lfc[g] != 0 {
				break
			}
		}
	}
	sf := make([]float64, N)
	group := make([]int, N)
	for s := 0; s < N; s++ {
		sf[s] = math.Exp(r.Normal(0, p.Float("size_factor_sd", 0.2)))
		if s >= nA {
			group[s] = 1
		}
	}
	counts := make([][]int, G)
	zi := p.Float("zero_inflation", 0)
	for g := 0; g < G; g++ {
		counts[g] = make([]int, N)
		for s := 0; s < N; s++ {
			mu := base[g] * sf[s] * math.Pow(2, lfc[g]*float64(group[s]))
			c := r.NegBinom(mu, disp[g])
			if zi > 0 && r.Float64() < zi {
				c = 0
			}
			counts[g][s] = c
		}
	}
	spiked := make([]int, G)
	spikeSample := make([]string, G)
	nSpikes := p.Int("spikes", 0)
	fmin, fmax := p.Float("spike_fold_min", 20), p.Float("spike_fold_max", 60)
	for _, g := range r.Choose(G, nSpikes) {
		s := r.IntN(N)
		fold := fmin + r.Float64()*(fmax-fmin)
		counts[g][s] = int(math.Round(float64(counts[g][s]+5) * fold))
		spiked[g] = 1
		spikeSample[g] = sampleName(s)
	}

	// write counts (genes x samples)
	cf := filepath.Join(ctx.OutDir, "counts.tsv")
	f, err := os.Create(cf)
	if err != nil {
		return nil, err
	}
	w := bufio.NewWriter(f)
	w.WriteString("gene")
	for s := 0; s < N; s++ {
		w.WriteString("\t" + sampleName(s))
	}
	w.WriteString("\n")
	for g := 0; g < G; g++ {
		w.WriteString(ids[g])
		for s := 0; s < N; s++ {
			w.WriteString("\t" + strconv.Itoa(counts[g][s]))
		}
		w.WriteString("\n")
	}
	if err := w.Flush(); err != nil {
		return nil, err
	}
	f.Close()

	meta := sdk.NewTable("metadata", "sample", condCol)
	for s := 0; s < N; s++ {
		meta.AddRow(sampleName(s), levels[group[s]])
	}
	mf := filepath.Join(ctx.OutDir, "metadata.tsv")
	if err := meta.WriteTSV(mf); err != nil {
		return nil, err
	}

	truth := sdk.NewTable("truth", "gene", "true_log2fc", "is_de", "is_null", "spiked", "spike_sample", "base_mean", "dispersion")
	for g := 0; g < G; g++ {
		de := "0"
		null := "1"
		if isDE[g] {
			de, null = "1", "0"
		}
		truth.AddRow(ids[g], sdk.FormatFloat(lfc[g]), de, null, strconv.Itoa(spiked[g]), spikeSample[g],
			sdk.FormatFloat(base[g]), sdk.FormatFloat(disp[g]))
	}
	return &sdk.GenResult{
		Files:    map[string]string{"counts": cf, "metadata": mf},
		Truth:    truth,
		TruthKey: "gene",
		Scalars: map[string]float64{
			"n_genes": float64(G), "n_de": float64(nDE), "n_spiked": float64(nSpikes),
			"n_samples": float64(N), "n_group_a": float64(nA), "n_group_b": float64(nB),
		},
	}, nil
}

func sampleName(s int) string { return fmt.Sprintf("S%02d", s+1) }

func geneIDs(style string, n int, r *stats.RNG) []string {
	ids := make([]string, n)
	for i := range ids {
		switch style {
		case "ensembl_versioned":
			ids[i] = fmt.Sprintf("ENSG%011d.%d", 100000+i*7, 1+r.IntN(20))
		default:
			ids[i] = fmt.Sprintf("GENE%05d", i+1)
		}
	}
	if style == "excel_traps" {
		for i, t := range excelTrapGenes {
			if i*3 < n {
				ids[i*3] = t
			}
		}
	}
	return ids
}

// readMatrix reads a TSV with header; first column is the row id.
func readLines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.TrimRight(string(data), "\n")
	if s == "" {
		return nil, nil
	}
	return strings.Split(s, "\n"), nil
}

func writeLines(path string, lines []string) error {
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}
