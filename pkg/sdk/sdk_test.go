package sdk

import (
	"strings"
	"testing"
)

func testTable() *Table {
	t := NewTable("res", "gene", "padj", "lfc", "label")
	t.AddRow("g1", "0.01", "1.5", "up")
	t.AddRow("g2", "0.2", "-2", "down")
	t.AddRow("g3", "NA", "0.1", "flat")
	t.AddRow("g4", "0.001", "-0.4", "down")
	return t
}

func TestFilter(t *testing.T) {
	tb := testTable()
	cases := map[string]string{
		"padj < 0.05":                          "1001",
		"padj < 0.05 and abs(lfc) > 1":         "1000",
		"not (padj < 0.05)":                    "0110",
		"is_na(padj) or label == 'up'":         "1010",
		"lfc * 2 >= -1":                        "1011",
		"":                                     "1111",
		"label != \"down\" and sign(lfc) == 1": "1010",
		"startswith(gene, 'g') and not endswith(label, 'wn')": "1010",
		"contains(label, 'o') and len(gene) == 2":             "0101",
	}
	for expr, want := range cases {
		m, err := Filter(tb, expr)
		if err != nil {
			t.Fatalf("%q: %v", expr, err)
		}
		var b strings.Builder
		for _, v := range m {
			if v {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		if b.String() != want {
			t.Errorf("%q = %s, want %s", expr, b.String(), want)
		}
	}
	if _, err := Filter(tb, "pvalue < 0.05"); err == nil || !strings.Contains(err.Error(), "no column") {
		t.Errorf("want missing column error, got %v", err)
	}
	if _, err := Filter(tb, "padj = 0.05"); err == nil {
		t.Error("want error for single =")
	}
}

func TestJoinAndParse(t *testing.T) {
	out, err := ParseDelimited("o", strings.NewReader("gene\tx\ng2\t5\ng9\t1\n"), ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	j, unmatched, err := out.Join("gene", testTable(), "gene", "truth.")
	if err != nil {
		t.Fatal(err)
	}
	if unmatched != 1 || j.Value(0, "truth.lfc") != "-2" || j.Value(1, "truth.lfc") != "" {
		t.Fatalf("join wrong: %+v unmatched=%d", j.Rows, unmatched)
	}
	// R-style header lacking the row-name column
	r, _ := ParseDelimited("r", strings.NewReader("a\tb\nrow1\t1\t2\n"), ReadOptions{})
	if r.Columns[0] != "row" || r.Value(0, "b") != "2" {
		t.Fatalf("R header shift failed: %v", r.Columns)
	}
}

func TestArgs(t *testing.T) {
	a := Args{"n": int64(3), "f": "0.5", "b": true, "l": []any{"x", int64(2)}}
	if a.Int("n", 0) != 3 || a.Float("f", 0) != 0.5 || !a.Bool("b", false) || a.String("missing", "d") != "d" {
		t.Fatal("args helpers wrong")
	}
	if l := a.Strings("l"); len(l) != 2 || l[1] != "2" {
		t.Fatalf("Strings = %v", l)
	}
	if Worst(Pass, XFail) != XFail || Worst(Fail, Warn) != Fail {
		t.Fatal("Worst wrong")
	}
}
