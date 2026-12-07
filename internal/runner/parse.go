package runner

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

// ParseOutput loads a tool output file according to its spec. Gzip/BGZF
// files (e.g. .vcf.gz) are decompressed transparently, and `derive`
// columns are added.
func ParseOutput(o *spec.Output, path string) (*sdk.Table, error) {
	path, cleanup, err := maybeGunzip(path)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	t, err := parseFormat(o, path)
	if err != nil {
		return nil, err
	}
	for _, col := range sortedKeys(o.Derive) {
		if err := derive(t, col, o.Derive[col]); err != nil {
			return nil, fmt.Errorf("derive.%s: %v", col, err)
		}
	}
	return t, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var placeholder = regexp.MustCompile(`\{([^{}]+)\}`)

// derive adds a column from a template like "{chrom}:{start}-{end}".
func derive(t *sdk.Table, col, tpl string) error {
	for _, m := range placeholder.FindAllStringSubmatch(tpl, -1) {
		if !t.Has(m[1]) {
			return fmt.Errorf("no column %q (columns: %s)", m[1], strings.Join(t.Columns, ", "))
		}
	}
	vals := make([]string, t.Len())
	for i := range vals {
		vals[i] = placeholder.ReplaceAllStringFunc(tpl, func(m string) string { return t.Value(i, m[1:len(m)-1]) })
	}
	if t.Has(col) {
		idx := t.ColIndex(col)
		for i := range t.Rows {
			t.Rows[i][idx] = vals[i]
		}
		return nil
	}
	t.AddColumn(col, vals)
	return nil
}

// maybeGunzip decompresses gzip/BGZF files into a temporary file.
func maybeGunzip(path string) (string, func(), error) {
	noop := func() {}
	f, err := os.Open(path)
	if err != nil {
		return "", noop, err
	}
	defer f.Close()
	magic := make([]byte, 2)
	if n, _ := io.ReadFull(f, magic); n < 2 || magic[0] != 0x1f || magic[1] != 0x8b {
		return path, noop, nil
	}
	f.Seek(0, 0)
	zr, err := gzip.NewReader(f) // reads all members, so BGZF works
	if err != nil {
		return "", noop, err
	}
	tmp, err := os.CreateTemp("", "bioaudit-gunzip-*")
	if err != nil {
		return "", noop, err
	}
	if _, err := io.Copy(tmp, zr); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return "", noop, fmt.Errorf("decompressing %s: %v", path, err)
	}
	tmp.Close()
	return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
}

// TableDigest fingerprints a table's content independent of row order, so
// equal results compare equal even if a multithreaded tool reorders rows.
func TableDigest(t *sdk.Table) string {
	rows := make([]string, len(t.Rows))
	for i, r := range t.Rows {
		rows[i] = strings.Join(r, "\t")
	}
	sort.Strings(rows)
	h := sha256.New()
	h.Write([]byte(strings.Join(t.Columns, "\t") + "\n"))
	for _, r := range rows {
		h.Write([]byte(r + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func parseFormat(o *spec.Output, path string) (*sdk.Table, error) {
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
		return parseVCF(o.Name, path)
	case "sam":
		return parseSAM(o.Name, path)
	case "picard_metrics":
		return parsePicardMetrics(o.Name, path)
	case "fastq":
		return parseFASTQ(o.Name, path)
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
	if f, ok := sdk.LookupFormat(o.Format); ok {
		return f.Fn(path, sdk.Args(o.Args))
	}
	return nil, fmt.Errorf("unknown output format %q", o.Format)
}

// parseVCF reads a VCF into one row per (record, ALT allele) with derived
// columns: id (CHROM:POS:REF:ALT), vtype (snp|indel|mnp|other), gt (first
// sample genotype) and gt_class (hom_ref|het|hom_alt|missing for this ALT).
// Symbolic gVCF alleles (<NON_REF>, <*>, *) are skipped.
func parseVCF(name, path string) (*sdk.Table, error) {
	raw, err := sdk.ReadDelimited(name, path, sdk.ReadOptions{Comment: "##"})
	if err != nil {
		return nil, err
	}
	if len(raw.Columns) == 0 {
		return sdk.NewTable(name, "CHROM", "POS", "ID", "REF", "ALT", "QUAL", "FILTER", "INFO", "id", "vtype", "gt", "gt_class", "alt_index"), nil
	}
	raw.RenameColumn(raw.Columns[0], strings.TrimPrefix(raw.Columns[0], "#"))
	cols := append(append([]string{}, raw.Columns...), "id", "vtype", "gt", "gt_class", "alt_index")
	t := sdk.NewTable(name, cols...)
	fmtIdx, sampleIdx := raw.ColIndex("FORMAT"), raw.ColIndex("FORMAT")+1
	for r := range raw.Rows {
		ref, alts := raw.Value(r, "REF"), strings.Split(raw.Value(r, "ALT"), ",")
		gt := ""
		if fmtIdx >= 0 && sampleIdx < len(raw.Rows[r]) {
			keys := strings.Split(raw.Rows[r][fmtIdx], ":")
			vals := strings.Split(raw.Rows[r][sampleIdx], ":")
			for k, key := range keys {
				if key == "GT" && k < len(vals) {
					gt = vals[k]
				}
			}
		}
		for ai, alt := range alts {
			if alt == "." || alt == "*" || strings.HasPrefix(alt, "<") {
				continue
			}
			row := append([]string{}, raw.Rows[r]...)
			for len(row) < len(raw.Columns) {
				row = append(row, "")
			}
			row[raw.ColIndex("ALT")] = alt
			vt := "other"
			switch {
			case len(ref) == 1 && len(alt) == 1:
				vt = "snp"
			case len(ref) != len(alt):
				vt = "indel"
			case len(ref) == len(alt):
				vt = "mnp"
			}
			id := fmt.Sprintf("%s:%s:%s:%s", raw.Value(r, "CHROM"), raw.Value(r, "POS"), ref, alt)
			row = append(row, id, vt, gt, gtClass(gt, ai+1), strconv.Itoa(ai+1))
			t.Rows = append(t.Rows, row)
		}
	}
	return t, nil
}

// gtClass classifies a genotype relative to one ALT allele index.
func gtClass(gt string, allele int) string {
	if gt == "" {
		return "missing"
	}
	parts := strings.FieldsFunc(gt, func(r rune) bool { return r == '/' || r == '|' })
	n, missing := 0, 0
	a := strconv.Itoa(allele)
	for _, p := range parts {
		switch p {
		case ".":
			missing++
		case a:
			n++
		}
	}
	switch {
	case missing == len(parts):
		return "missing"
	case n == 0:
		return "hom_ref"
	case n == len(parts):
		return "hom_alt"
	}
	return "het"
}

// parseSAM reads alignments (header skipped, SEQ/QUAL dropped) with derived
// columns: id (QNAME/1 or /2 for paired reads), mapped, primary, NH.
func parseSAM(name, path string) (*sdk.Table, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	t := sdk.NewTable(name, "QNAME", "FLAG", "RNAME", "POS", "MAPQ", "CIGAR", "RNEXT", "PNEXT", "TLEN", "TAGS",
		"id", "mapped", "primary", "NH", "duplicate")
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '@' {
			continue
		}
		fs := strings.Split(line, "\t")
		if len(fs) < 11 {
			return nil, fmt.Errorf("malformed SAM line: %.80s", line)
		}
		flag, _ := strconv.Atoi(fs[1])
		id := fs[0]
		switch {
		case flag&0x40 != 0:
			id += "/1"
		case flag&0x80 != 0:
			id += "/2"
		}
		mapped, primary, nh := "1", "1", ""
		if flag&0x4 != 0 {
			mapped = "0"
		}
		if flag&0x100 != 0 || flag&0x800 != 0 {
			primary = "0"
		}
		tags := ""
		if len(fs) > 11 {
			tags = strings.Join(fs[11:], " ")
			for _, tg := range fs[11:] {
				if strings.HasPrefix(tg, "NH:i:") {
					nh = tg[5:]
				}
			}
		}
		dup := "0"
		if flag&0x400 != 0 {
			dup = "1"
		}
		t.AddRow(fs[0], fs[1], fs[2], fs[3], fs[4], fs[5], fs[6], fs[7], fs[8], tags, id, mapped, primary, nh, dup)
	}
	return t, sc.Err()
}

// parsePicardMetrics reads the "## METRICS CLASS" table of Picard/GATK
// metrics files (e.g. CollectAlignmentSummaryMetrics, MarkDuplicates).
func parsePicardMetrics(name, path string) (*sdk.Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "## METRICS CLASS") {
			continue
		}
		var body []string
		for _, b := range lines[i+1:] {
			if strings.TrimSpace(b) == "" || strings.HasPrefix(b, "#") {
				break
			}
			body = append(body, b)
		}
		return sdk.ParseDelimited(name, strings.NewReader(strings.Join(body, "\n")+"\n"), sdk.ReadOptions{})
	}
	return nil, fmt.Errorf("no '## METRICS CLASS' section in %s", filepath.Base(path))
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

// parseFASTQ reads records as rows: name (first word of the header, with a
// trailing /1 or /2 kept), length, mean_qual (Phred+33) and seq.
func parseFASTQ(name, path string) (*sdk.Table, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	t := sdk.NewTable(name, "name", "length", "mean_qual", "seq")
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	var rec [4]string
	n := 0
	for sc.Scan() {
		rec[n%4] = sc.Text()
		n++
		if n%4 != 0 {
			continue
		}
		if !strings.HasPrefix(rec[0], "@") || !strings.HasPrefix(rec[2], "+") {
			return nil, fmt.Errorf("malformed FASTQ record %d: %.80s", n/4, rec[0])
		}
		id := strings.Fields(rec[0][1:] + " ")[0]
		q := 0.0
		for i := 0; i < len(rec[3]); i++ {
			q += float64(rec[3][i]) - 33
		}
		mq := "NA"
		if len(rec[3]) > 0 {
			mq = sdk.FormatFloat(math.Round(q/float64(len(rec[3]))*100) / 100)
		}
		t.AddRow(id, strconv.Itoa(len(rec[1])), mq, rec[1])
	}
	if n%4 != 0 {
		return nil, fmt.Errorf("truncated FASTQ: %d lines", n)
	}
	return t, sc.Err()
}
