package sdk

import (
	"bufio"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

// Table is a simple column-named table of text cells. Tool outputs, truth
// data and user data are all loaded as Tables so checks can work on any of
// them the same way.
type Table struct {
	Name    string
	Columns []string
	Rows    [][]string
	idx     map[string]int
}

// NewTable creates an empty table with the given columns.
func NewTable(name string, columns ...string) *Table {
	t := &Table{Name: name, Columns: append([]string(nil), columns...)}
	t.reindex()
	return t
}

func (t *Table) reindex() {
	t.idx = make(map[string]int, len(t.Columns))
	for i, c := range t.Columns {
		if _, dup := t.idx[c]; !dup {
			t.idx[c] = i
		}
	}
}

// Len is the number of rows.
func (t *Table) Len() int { return len(t.Rows) }

// Has reports whether the table has a column.
func (t *Table) Has(col string) bool {
	if t.idx == nil {
		t.reindex()
	}
	_, ok := t.idx[col]
	return ok
}

// ColIndex returns the index of a column or -1.
func (t *Table) ColIndex(col string) int {
	if t.idx == nil {
		t.reindex()
	}
	if i, ok := t.idx[col]; ok {
		return i
	}
	return -1
}

// AddRow appends a row (padded or truncated to the column count).
func (t *Table) AddRow(vals ...string) {
	row := make([]string, len(t.Columns))
	copy(row, vals)
	t.Rows = append(t.Rows, row)
}

// AddColumn appends a column with the given values.
func (t *Table) AddColumn(name string, vals []string) {
	t.Columns = append(t.Columns, name)
	for i := range t.Rows {
		v := ""
		if i < len(vals) {
			v = vals[i]
		}
		t.Rows[i] = append(t.Rows[i], v)
	}
	t.reindex()
}

// RenameColumn renames a column; it returns false if old does not exist.
func (t *Table) RenameColumn(old, name string) bool {
	i := t.ColIndex(old)
	if i < 0 {
		return false
	}
	t.Columns[i] = name
	t.reindex()
	return true
}

// Value returns a cell, or "" if the column is missing.
func (t *Table) Value(row int, col string) string {
	i := t.ColIndex(col)
	if i < 0 || row >= len(t.Rows) || i >= len(t.Rows[row]) {
		return ""
	}
	return t.Rows[row][i]
}

// Strings returns a column as text.
func (t *Table) Strings(col string) ([]string, error) {
	i := t.ColIndex(col)
	if i < 0 {
		return nil, t.missing(col)
	}
	out := make([]string, len(t.Rows))
	for r, row := range t.Rows {
		if i < len(row) {
			out[r] = row[i]
		}
	}
	return out, nil
}

// Floats returns a column as numbers; NA/NaN/empty cells become NaN.
func (t *Table) Floats(col string) ([]float64, error) {
	s, err := t.Strings(col)
	if err != nil {
		return nil, err
	}
	out := make([]float64, len(s))
	for i, v := range s {
		out[i] = ParseFloat(v)
	}
	return out, nil
}

func (t *Table) missing(col string) error {
	return fmt.Errorf("table %q has no column %q (columns: %s)", t.Name, col, strings.Join(t.Columns, ", "))
}

// ParseFloat parses a cell, mapping NA, NaN, null, "" and unparsable text to
// NaN, and Inf/-Inf to infinities.
func ParseFloat(s string) float64 {
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "", "na", "nan", "null", "none", "n/a", ".":
		return math.NaN()
	case "inf", "+inf", "infinity":
		return math.Inf(1)
	case "-inf", "-infinity":
		return math.Inf(-1)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return math.NaN()
	}
	return f
}

// KeyIndex maps the values of a key column to row numbers. Duplicate keys
// are reported in dups.
func (t *Table) KeyIndex(key string) (map[string]int, []string, error) {
	ks, err := t.Strings(key)
	if err != nil {
		return nil, nil, err
	}
	m := make(map[string]int, len(ks))
	var dups []string
	for i, k := range ks {
		if _, ok := m[k]; ok {
			dups = append(dups, k)
			continue
		}
		m[k] = i
	}
	return m, dups, nil
}

// Join adds the columns of other (prefixed, e.g. "truth.") to t by matching
// key columns. Rows of t without a match get empty cells. It returns a new
// table and the number of unmatched rows.
func (t *Table) Join(key string, other *Table, otherKey, prefix string) (*Table, int, error) {
	if !t.Has(key) {
		return nil, 0, t.missing(key)
	}
	oi, _, err := other.KeyIndex(otherKey)
	if err != nil {
		return nil, 0, err
	}
	cols := append([]string(nil), t.Columns...)
	for _, c := range other.Columns {
		cols = append(cols, prefix+c)
	}
	out := NewTable(t.Name, cols...)
	keys, _ := t.Strings(key)
	unmatched := 0
	for r, row := range t.Rows {
		nr := make([]string, 0, len(cols))
		nr = append(nr, row...)
		for len(nr) < len(t.Columns) {
			nr = append(nr, "")
		}
		if j, ok := oi[keys[r]]; ok {
			nr = append(nr, other.Rows[j]...)
			for len(nr) < len(cols) {
				nr = append(nr, "")
			}
		} else {
			unmatched++
			nr = append(nr, make([]string, len(other.Columns))...)
		}
		out.Rows = append(out.Rows, nr)
	}
	return out, unmatched, nil
}

// Select returns the rows where mask is true.
func (t *Table) Select(mask []bool) *Table {
	out := NewTable(t.Name, t.Columns...)
	for i, row := range t.Rows {
		if i < len(mask) && mask[i] {
			out.Rows = append(out.Rows, row)
		}
	}
	return out
}

// ReadOptions controls ReadDelimited.
type ReadOptions struct {
	Delimiter rune // default tab
	NoHeader  bool // if true, columns are named by Columns or c1..cN
	Columns   []string
	Comment   string // lines starting with this prefix are skipped (e.g. "#")
	SkipLines int
}

// ReadDelimited reads a TSV/CSV file into a Table.
func ReadDelimited(name, path string, opt ReadOptions) (*Table, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseDelimited(name, f, opt)
}

// ParseDelimited parses delimited text.
func ParseDelimited(name string, r io.Reader, opt ReadOptions) (*Table, error) {
	if opt.Delimiter == 0 {
		opt.Delimiter = '\t'
	}
	br := bufio.NewReader(r)
	var b strings.Builder
	skipped := 0
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if skipped < opt.SkipLines {
				skipped++
			} else if opt.Comment == "" || !strings.HasPrefix(line, opt.Comment) {
				if strings.TrimSpace(line) != "" {
					b.WriteString(line)
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	cr := csv.NewReader(strings.NewReader(b.String()))
	cr.Comma = opt.Delimiter
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	if opt.Delimiter == '\t' {
		cr.LazyQuotes = true
	}
	recs, err := cr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	t := &Table{Name: name}
	if len(recs) == 0 {
		t.Columns = opt.Columns
		t.reindex()
		return t, nil
	}
	if opt.NoHeader {
		width := 0
		for _, r := range recs {
			width = max(width, len(r))
		}
		for i := 0; i < width; i++ {
			if i < len(opt.Columns) {
				t.Columns = append(t.Columns, opt.Columns[i])
			} else {
				t.Columns = append(t.Columns, fmt.Sprintf("c%d", i+1))
			}
		}
		t.Rows = recs
	} else {
		t.Columns = recs[0]
		t.Rows = recs[1:]
		// R writes a header without the row-name column: shift names right.
		if len(t.Rows) > 0 && len(t.Rows[0]) == len(t.Columns)+1 {
			t.Columns = append([]string{"row"}, t.Columns...)
		}
		if len(opt.Columns) > 0 {
			for i := range t.Columns {
				if i < len(opt.Columns) {
					t.Columns[i] = opt.Columns[i]
				}
			}
		}
	}
	t.reindex()
	return t, nil
}

// WriteTSV writes the table as tab-separated text with a header.
func (t *Table) WriteTSV(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	w.WriteString(strings.Join(t.Columns, "\t") + "\n")
	for _, row := range t.Rows {
		w.WriteString(strings.Join(row, "\t") + "\n")
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// FormatFloat formats a number compactly for tables and reports.
func FormatFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NA"
	case math.IsInf(f, 1):
		return "Inf"
	case math.IsInf(f, -1):
		return "-Inf"
	case f == math.Trunc(f) && math.Abs(f) < 1e15:
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', 6, 64)
}
