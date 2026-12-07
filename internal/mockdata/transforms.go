package mockdata

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

// Transforms rewrite input files. Metamorphic transforms change the input in
// a way whose effect on the output is known (e.g. reordering rows must not
// change results; swapping group labels must negate fold changes). Corruption
// transforms produce malformed input that a robust tool should reject loudly.
func init() {
	reg := func(name, doc string, params []sdk.ParamDoc, fn sdk.TransformFunc) {
		sdk.RegisterTransform(sdk.TransformInfo{Name: name, Doc: doc, Params: params, Fn: fn})
	}
	inputParam := sdk.ParamDoc{Name: "input", Doc: "which input file to transform"}
	headerParam := sdk.ParamDoc{Name: "header", Default: "true", Doc: "first line is a header (kept in place)"}
	commentParam := sdk.ParamDoc{Name: "comment", Default: "#", Doc: "comment/header-line prefix kept at top"}

	reg("permute_rows", "Shuffle data rows (header and comment lines stay on top). Results should not depend on row order.",
		[]sdk.ParamDoc{inputParam, headerParam, commentParam}, permuteRows)
	reg("permute_columns", "Shuffle sample columns of a matrix (first column stays). Results should not depend on sample order.",
		[]sdk.ParamDoc{inputParam}, permuteColumns)
	reg("swap_labels", "Swap two values of a column in a sample sheet, e.g. condition A<->B. Fold changes should negate.",
		[]sdk.ParamDoc{inputParam, {Name: "column", Default: "condition"}, {Name: "a", Default: "A"}, {Name: "b", Default: "B"}}, swapLabels)
	reg("scale_values", "Multiply every numeric matrix cell by a factor (counts are rounded). Normalized results should be (nearly) unchanged.",
		[]sdk.ParamDoc{inputParam, {Name: "factor", Default: "2"}, {Name: "round", Default: "true"}}, scaleValues)
	reg("rename_ids", "Add a prefix to row identifiers (first column). Results should be identical apart from the IDs.",
		[]sdk.ParamDoc{inputParam, {Name: "prefix", Default: "X_"}}, renameIDs)
	reg("duplicate_rows", "Duplicate a fraction of data rows (corruption: duplicate IDs).",
		[]sdk.ParamDoc{inputParam, {Name: "fraction", Default: "0.05"}}, duplicateRows)
	reg("truncate", "Cut the file in the middle of a line (corruption: incomplete download).",
		[]sdk.ParamDoc{inputParam, {Name: "keep_fraction", Default: "0.5"}}, truncateFile)
	reg("inject_values", "Replace random numeric cells with a value such as -1, 1.5, NA or text (corruption).",
		[]sdk.ParamDoc{inputParam, {Name: "value", Default: "-1"}, {Name: "count", Default: "5"}}, injectValues)
	reg("empty", "Replace the file with an empty one (or header only).",
		[]sdk.ParamDoc{inputParam, {Name: "keep_header", Default: "true"}}, emptyFile)
	reg("drop_column", "Remove a column by name (corruption: missing column).",
		[]sdk.ParamDoc{inputParam, {Name: "column"}}, dropColumn)
}

func target(ctx *sdk.TransformContext) (string, string, error) {
	name := ctx.Args.String("input", "")
	if name == "" {
		if len(ctx.Files) == 1 {
			for k := range ctx.Files {
				name = k
			}
		} else {
			return "", "", fmt.Errorf("transform needs `input:` (one of the test inputs)")
		}
	}
	path, ok := ctx.Files[name]
	if !ok {
		return "", "", fmt.Errorf("transform: no input named %q", name)
	}
	return name, path, nil
}

// rewrite applies fn to the target file's lines and writes the result.
func rewrite(ctx *sdk.TransformContext, fn func(lines []string, r *stats.RNG) ([]string, error)) (map[string]string, error) {
	name, path, err := target(ctx)
	if err != nil {
		return nil, err
	}
	lines, err := readLines(path)
	if err != nil {
		return nil, err
	}
	out, err := fn(lines, stats.NewRNG(ctx.Seed))
	if err != nil {
		return nil, err
	}
	dst := filepath.Join(ctx.OutDir, filepath.Base(path))
	if err := writeLines(dst, out); err != nil {
		return nil, err
	}
	files := map[string]string{}
	for k, v := range ctx.Files {
		files[k] = v
	}
	files[name] = dst
	return files, nil
}

func splitHead(lines []string, header bool, comment string) (head, body []string) {
	i := 0
	for i < len(lines) && comment != "" && strings.HasPrefix(lines[i], comment) {
		i++
	}
	if header && i < len(lines) {
		i++
	}
	return lines[:i], lines[i:]
}

func permuteRows(ctx *sdk.TransformContext) (map[string]string, error) {
	return rewrite(ctx, func(lines []string, r *stats.RNG) ([]string, error) {
		head, body := splitHead(lines, ctx.Args.Bool("header", true), ctx.Args.String("comment", "#"))
		perm := r.Perm(len(body))
		out := append([]string(nil), head...)
		for _, i := range perm {
			out = append(out, body[i])
		}
		return out, nil
	})
}

func permuteColumns(ctx *sdk.TransformContext) (map[string]string, error) {
	return rewrite(ctx, func(lines []string, r *stats.RNG) ([]string, error) {
		if len(lines) == 0 {
			return lines, nil
		}
		ncol := len(strings.Split(lines[0], "\t"))
		perm := append([]int{0}, r.Perm(ncol-1)...)
		for i := 1; i < len(perm); i++ {
			perm[i]++
		}
		out := make([]string, len(lines))
		for li, l := range lines {
			f := strings.Split(l, "\t")
			if len(f) != ncol {
				return nil, fmt.Errorf("line %d has %d columns, expected %d", li+1, len(f), ncol)
			}
			g := make([]string, ncol)
			for i, j := range perm {
				g[i] = f[j]
			}
			out[li] = strings.Join(g, "\t")
		}
		return out, nil
	})
}

func swapLabels(ctx *sdk.TransformContext) (map[string]string, error) {
	col := ctx.Args.String("column", "condition")
	a, b := ctx.Args.String("a", "A"), ctx.Args.String("b", "B")
	return rewrite(ctx, func(lines []string, _ *stats.RNG) ([]string, error) {
		if len(lines) == 0 {
			return lines, nil
		}
		h := strings.Split(lines[0], "\t")
		ci := indexOf(h, col)
		if ci < 0 {
			return nil, fmt.Errorf("swap_labels: no column %q in header %v", col, h)
		}
		out := []string{lines[0]}
		for _, l := range lines[1:] {
			f := strings.Split(l, "\t")
			if ci < len(f) {
				switch f[ci] {
				case a:
					f[ci] = b
				case b:
					f[ci] = a
				}
			}
			out = append(out, strings.Join(f, "\t"))
		}
		return out, nil
	})
}

func scaleValues(ctx *sdk.TransformContext) (map[string]string, error) {
	k := ctx.Args.Float("factor", 2)
	round := ctx.Args.Bool("round", true)
	return rewrite(ctx, func(lines []string, _ *stats.RNG) ([]string, error) {
		out := append([]string(nil), lines...)
		for li := 1; li < len(out); li++ {
			f := strings.Split(out[li], "\t")
			for i := 1; i < len(f); i++ {
				v, err := strconv.ParseFloat(f[i], 64)
				if err != nil {
					continue
				}
				v *= k
				if round {
					f[i] = strconv.FormatInt(int64(math.Round(v)), 10)
				} else {
					f[i] = strconv.FormatFloat(v, 'g', -1, 64)
				}
			}
			out[li] = strings.Join(f, "\t")
		}
		return out, nil
	})
}

func renameIDs(ctx *sdk.TransformContext) (map[string]string, error) {
	prefix := ctx.Args.String("prefix", "X_")
	return rewrite(ctx, func(lines []string, _ *stats.RNG) ([]string, error) {
		out := append([]string(nil), lines...)
		for li := 1; li < len(out); li++ {
			out[li] = prefix + out[li]
		}
		return out, nil
	})
}

func duplicateRows(ctx *sdk.TransformContext) (map[string]string, error) {
	frac := ctx.Args.Float("fraction", 0.05)
	return rewrite(ctx, func(lines []string, r *stats.RNG) ([]string, error) {
		head, body := splitHead(lines, true, "#")
		out := append(append([]string(nil), head...), body...)
		for _, i := range r.Choose(len(body), max(1, int(frac*float64(len(body))))) {
			out = append(out, body[i])
		}
		return out, nil
	})
}

func truncateFile(ctx *sdk.TransformContext) (map[string]string, error) {
	name, path, err := target(ctx)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cut := int(float64(len(data)) * ctx.Args.Float("keep_fraction", 0.5))
	// make sure we cut inside a line
	for cut > 0 && cut < len(data) && data[cut-1] == '\n' {
		cut++
	}
	dst := filepath.Join(ctx.OutDir, filepath.Base(path))
	if err := os.WriteFile(dst, data[:min(cut, len(data))], 0o644); err != nil {
		return nil, err
	}
	files := map[string]string{}
	for k, v := range ctx.Files {
		files[k] = v
	}
	files[name] = dst
	return files, nil
}

func injectValues(ctx *sdk.TransformContext) (map[string]string, error) {
	val := ctx.Args.String("value", "-1")
	n := ctx.Args.Int("count", 5)
	return rewrite(ctx, func(lines []string, r *stats.RNG) ([]string, error) {
		out := append([]string(nil), lines...)
		if len(out) < 2 {
			return out, nil
		}
		for k := 0; k < n; k++ {
			li := 1 + r.IntN(len(out)-1)
			f := strings.Split(out[li], "\t")
			if len(f) < 2 {
				continue
			}
			f[1+r.IntN(len(f)-1)] = val
			out[li] = strings.Join(f, "\t")
		}
		return out, nil
	})
}

func emptyFile(ctx *sdk.TransformContext) (map[string]string, error) {
	keep := ctx.Args.Bool("keep_header", true)
	return rewrite(ctx, func(lines []string, _ *stats.RNG) ([]string, error) {
		if keep && len(lines) > 0 {
			return lines[:1], nil
		}
		return []string{}, nil
	})
}

func dropColumn(ctx *sdk.TransformContext) (map[string]string, error) {
	col := ctx.Args.String("column", "")
	return rewrite(ctx, func(lines []string, _ *stats.RNG) ([]string, error) {
		if len(lines) == 0 {
			return lines, nil
		}
		ci := indexOf(strings.Split(lines[0], "\t"), col)
		if ci < 0 {
			return nil, fmt.Errorf("drop_column: no column %q", col)
		}
		out := make([]string, len(lines))
		for i, l := range lines {
			f := strings.Split(l, "\t")
			if ci < len(f) {
				f = append(f[:ci], f[ci+1:]...)
			}
			out[i] = strings.Join(f, "\t")
		}
		return out, nil
	})
}

func init() {
	reg := func(name, doc string, params []sdk.ParamDoc, fn sdk.TransformFunc) {
		sdk.RegisterTransform(sdk.TransformInfo{Name: name, Doc: doc, Params: params, Fn: fn})
	}
	inputParam := sdk.ParamDoc{Name: "input", Doc: "which input file to transform"}
	reg("replace_text", "Regex find/replace on every line of a file, e.g. rename contigs in one file only (contig mismatch between reference, reads and annotation).",
		[]sdk.ParamDoc{inputParam, {Name: "pattern"}, {Name: "replace"}, {Name: "skip_prefix", Doc: "leave lines starting with this untouched"}}, replaceText)
	reg("swap_inputs", "Swap two inputs, e.g. read 1 and read 2 FASTQ files (strand-specific counts must swap).",
		[]sdk.ParamDoc{{Name: "a"}, {Name: "b"}}, swapInputs)
	reg("permute_fastq_pairs", "Shuffle the order of FASTQ records, applying the same permutation to every listed mate file so pairs stay in sync.",
		[]sdk.ParamDoc{{Name: "inputs", Doc: "list of FASTQ inputs (e.g. [reads_1, reads_2])"}}, permuteFastqPairs)
	reg("drop_fastq_records", "Remove some FASTQ records from one file only, so mates no longer pair up (corruption).",
		[]sdk.ParamDoc{inputParam, {Name: "count", Default: "10"}}, dropFastqRecords)
}

func replaceText(ctx *sdk.TransformContext) (map[string]string, error) {
	re, err := regexp.Compile(ctx.Args.String("pattern", ""))
	if err != nil {
		return nil, err
	}
	repl, skip := ctx.Args.String("replace", ""), ctx.Args.String("skip_prefix", "")
	return rewrite(ctx, func(lines []string, _ *stats.RNG) ([]string, error) {
		out := make([]string, len(lines))
		for i, l := range lines {
			if skip != "" && strings.HasPrefix(l, skip) {
				out[i] = l
				continue
			}
			out[i] = re.ReplaceAllString(l, repl)
		}
		return out, nil
	})
}

func swapInputs(ctx *sdk.TransformContext) (map[string]string, error) {
	a, b := ctx.Args.String("a", ""), ctx.Args.String("b", "")
	pa, okA := ctx.Files[a]
	pb, okB := ctx.Files[b]
	if !okA || !okB {
		return nil, fmt.Errorf("swap_inputs: need inputs %q and %q", a, b)
	}
	files := map[string]string{}
	for k, v := range ctx.Files {
		files[k] = v
	}
	files[a], files[b] = pb, pa
	return files, nil
}

func readFastq(path string) ([][4]string, error) {
	lines, err := readLines(path)
	if err != nil {
		return nil, err
	}
	if len(lines)%4 != 0 {
		return nil, fmt.Errorf("%s: %d lines is not a multiple of 4", path, len(lines))
	}
	recs := make([][4]string, len(lines)/4)
	for i := range recs {
		copy(recs[i][:], lines[4*i:4*i+4])
	}
	return recs, nil
}

func writeFastq(path string, recs [][4]string) error {
	lines := make([]string, 0, 4*len(recs))
	for _, r := range recs {
		lines = append(lines, r[:]...)
	}
	return writeLines(path, lines)
}

func permuteFastqPairs(ctx *sdk.TransformContext) (map[string]string, error) {
	ins := ctx.Args.Strings("inputs")
	if len(ins) == 0 {
		return nil, fmt.Errorf("permute_fastq_pairs: set inputs: [reads_1, reads_2]")
	}
	files := map[string]string{}
	for k, v := range ctx.Files {
		files[k] = v
	}
	var perm []int
	for _, in := range ins {
		p, ok := ctx.Files[in]
		if !ok {
			return nil, fmt.Errorf("permute_fastq_pairs: no input %q", in)
		}
		recs, err := readFastq(p)
		if err != nil {
			return nil, err
		}
		if perm == nil {
			perm = stats.NewRNG(ctx.Seed).Perm(len(recs))
		}
		if len(perm) != len(recs) {
			return nil, fmt.Errorf("permute_fastq_pairs: mate files differ in length")
		}
		out := make([][4]string, len(recs))
		for i, j := range perm {
			out[i] = recs[j]
		}
		dst := filepath.Join(ctx.OutDir, filepath.Base(p))
		if err := writeFastq(dst, out); err != nil {
			return nil, err
		}
		files[in] = dst
	}
	return files, nil
}

func dropFastqRecords(ctx *sdk.TransformContext) (map[string]string, error) {
	name, path, err := target(ctx)
	if err != nil {
		return nil, err
	}
	recs, err := readFastq(path)
	if err != nil {
		return nil, err
	}
	drop := map[int]bool{}
	for _, i := range stats.NewRNG(ctx.Seed).Choose(len(recs), ctx.Args.Int("count", 10)) {
		drop[i] = true
	}
	var kept [][4]string
	for i, r := range recs {
		if !drop[i] {
			kept = append(kept, r)
		}
	}
	dst := filepath.Join(ctx.OutDir, filepath.Base(path))
	if err := writeFastq(dst, kept); err != nil {
		return nil, err
	}
	files := map[string]string{}
	for k, v := range ctx.Files {
		files[k] = v
	}
	files[name] = dst
	return files, nil
}
