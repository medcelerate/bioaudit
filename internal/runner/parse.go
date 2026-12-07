package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

// ParseOutput loads a tool output file according to its spec.
func ParseOutput(o *spec.Output, path string) (*sdk.Table, error) {
	switch o.Format {
	case "tsv", "csv":
		d := '\t'
		if o.Format == "csv" {
			d = ','
		}
		return sdk.ReadDelimited(o.Name, path, sdk.ReadOptions{Delimiter: d, NoHeader: o.NoHead, Columns: o.Columns, Comment: o.Comment})
	case "bed":
		cols := o.Columns
		if len(cols) == 0 {
			cols = []string{"chrom", "start", "end", "name", "score", "strand"}
		}
		c := o.Comment
		if c == "" {
			c = "#"
		}
		t, err := sdk.ReadDelimited(o.Name, path, sdk.ReadOptions{NoHeader: true, Columns: cols, Comment: c})
		if err != nil {
			return nil, err
		}
		// convenient interval id (for joins with truth) and length
		if t.Has("chrom") && t.Has("start") && t.Has("end") {
			ids := make([]string, t.Len())
			lens := make([]string, t.Len())
			for i := range ids {
				ids[i] = fmt.Sprintf("%s:%s-%s", t.Value(i, "chrom"), t.Value(i, "start"), t.Value(i, "end"))
				lens[i] = sdk.FormatFloat(sdk.ParseFloat(t.Value(i, "end")) - sdk.ParseFloat(t.Value(i, "start")))
			}
			if !t.Has("id") {
				t.AddColumn("id", ids)
			}
			if !t.Has("length") {
				t.AddColumn("length", lens)
			}
		}
		return t, nil
	case "vcf":
		t, err := sdk.ReadDelimited(o.Name, path, sdk.ReadOptions{Comment: "##"})
		if err != nil {
			return nil, err
		}
		if len(t.Columns) > 0 {
			t.RenameColumn(t.Columns[0], strings.TrimPrefix(t.Columns[0], "#"))
		}
		return t, nil
	case "text":
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return ExtractText(o, string(data))
	case "json":
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return parseJSON(o.Name, f)
	}
	return nil, fmt.Errorf("unknown output format %q", o.Format)
}

// ExtractText turns text into a one-row table using the output's extract
// regexes (first capture group; thousands separators removed).
func ExtractText(o *spec.Output, text string) (*sdk.Table, error) {
	names := make([]string, 0, len(o.Extract))
	for k := range o.Extract {
		names = append(names, k)
	}
	sort.Strings(names)
	t := sdk.NewTable(o.Name, names...)
	row := make([]string, len(names))
	for i, n := range names {
		re, err := regexp.Compile("(?m)" + o.Extract[n])
		if err != nil {
			return nil, err
		}
		if m := re.FindStringSubmatch(text); len(m) > 1 {
			row[i] = strings.ReplaceAll(strings.TrimSpace(m[1]), ",", "")
		}
	}
	t.AddRow(row...)
	return t, nil
}

func parseJSON(name string, r io.Reader) (*sdk.Table, error) {
	var v any
	if err := json.NewDecoder(r).Decode(&v); err != nil {
		return nil, err
	}
	var rows []map[string]any
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if m, ok := e.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
	case map[string]any:
		rows = []map[string]any{x}
	default:
		return nil, fmt.Errorf("JSON output must be an object or an array of objects")
	}
	colSet := map[string]bool{}
	var cols []string
	for _, r := range rows {
		keys := make([]string, 0, len(r))
		for k := range r {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !colSet[k] {
				colSet[k] = true
				cols = append(cols, k)
			}
		}
	}
	t := sdk.NewTable(name, cols...)
	for _, r := range rows {
		vals := make([]string, len(cols))
		for i, c := range cols {
			switch x := r[c].(type) {
			case nil:
				vals[i] = "NA"
			case float64:
				vals[i] = sdk.FormatFloat(x)
			case string:
				vals[i] = x
			default:
				b, _ := json.Marshal(x)
				vals[i] = string(b)
			}
		}
		t.AddRow(vals...)
	}
	return t, nil
}

// Digest is the SHA-256 of a file (used to detect output changes between
// versions).
func Digest(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ComputeMetric evaluates one tool.yaml metric.
func ComputeMetric(m spec.Metric, outputs map[string]*sdk.Table) (float64, error) {
	t, ok := outputs[m.Output]
	if !ok {
		return math.NaN(), fmt.Errorf("metric %s: output %q not available", m.Name, m.Output)
	}
	mask, err := sdk.Filter(t, m.Where)
	if err != nil {
		return math.NaN(), err
	}
	n := 0
	for _, v := range mask {
		if v {
			n++
		}
	}
	switch m.Stat {
	case "count":
		return float64(n), nil
	case "fraction":
		return float64(n) / math.Max(1, float64(t.Len())), nil
	}
	v, err := t.Floats(m.Column)
	if err != nil {
		return math.NaN(), err
	}
	var xs []float64
	for i, x := range v {
		if mask[i] {
			xs = append(xs, x)
		}
	}
	switch m.Stat {
	case "sum":
		return stats.Sum(xs), nil
	case "mean":
		return stats.Mean(xs), nil
	case "median":
		return stats.Median(xs), nil
	case "median_abs":
		a := make([]float64, len(xs))
		for i, x := range xs {
			a[i] = math.Abs(x)
		}
		return stats.Median(a), nil
	case "sd":
		return stats.SD(xs), nil
	case "min":
		c := stats.Clean(xs)
		if len(c) == 0 {
			return math.NaN(), nil
		}
		sort.Float64s(c)
		return c[0], nil
	case "max":
		c := stats.Clean(xs)
		if len(c) == 0 {
			return math.NaN(), nil
		}
		sort.Float64s(c)
		return c[len(c)-1], nil
	case "value":
		if len(xs) == 0 {
			return math.NaN(), nil
		}
		return xs[0], nil
	}
	return math.NaN(), fmt.Errorf("unknown stat %q", m.Stat)
}
