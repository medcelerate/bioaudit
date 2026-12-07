package yamlx

import (
	"strings"
	"testing"
	"time"
)

type spec struct {
	Name     string            `yaml:"name"`
	Version  string            `yaml:"version"`
	Timeout  time.Duration     `yaml:"timeout"`
	Tags     []string          `yaml:"tags"`
	Command  string            `yaml:"command"`
	Script   string            `yaml:"script"`
	Folded   string            `yaml:"folded"`
	Params   map[string]any    `yaml:"params"`
	Env      map[string]string `yaml:"env"`
	Tests    []test            `yaml:"tests"`
	Enabled  bool              `yaml:"enabled"`
	Ratio    float64           `yaml:"ratio"`
	Matrix   [][]int           `yaml:"matrix"`
	Optional *test             `yaml:"optional"`
}

type test struct {
	Name   string           `yaml:"name"`
	Checks []map[string]any `yaml:"checks"`
	Seeds  []int            `yaml:"seeds"`
}

const doc = `---
# a comment
name: pydeseq2   # trailing comment
version: 1.10
timeout: 10m
tags: [rna-seq, "differential expression", 'it''s']
command: {{.EnvDir}}/bin/python wrapper.py --a {{.In.counts}}
script: |
  line one
    indented # not a comment
  line three
folded: >-
  a b
  c
params: {genes: 1500, frac: 0.2, name: "x: y", nested: {a: [1, 2]}, ver: 0.7.0}
env:
  KEY: "value with # hash"
enabled: yes
ratio: 1e-3
matrix:
  - [1, 2]
  - [3, 4]
tests:
- name: clean
  seeds: [1, 2]
  checks:
    - type: correlation
      min: 0.8
    - type: no_missing
- name: spike
  checks: []
`

func TestUnmarshal(t *testing.T) {
	var s spec
	if err := Unmarshal("t.yaml", []byte(doc), &s); err != nil {
		t.Fatal(err)
	}
	if s.Name != "pydeseq2" || s.Version != "1.10" || s.Timeout != 10*time.Minute {
		t.Fatalf("bad scalars: %+v", s)
	}
	if strings.Join(s.Tags, "|") != "rna-seq|differential expression|it's" {
		t.Fatalf("tags: %q", s.Tags)
	}
	if !strings.HasPrefix(s.Command, "{{.EnvDir}}/bin/python") {
		t.Fatalf("command: %q", s.Command)
	}
	if s.Script != "line one\n  indented # not a comment\nline three\n" {
		t.Fatalf("script: %q", s.Script)
	}
	if s.Folded != "a b c" {
		t.Fatalf("folded: %q", s.Folded)
	}
	if s.Params["genes"] != int64(1500) || s.Params["frac"] != 0.2 || s.Params["name"] != "x: y" || s.Params["ver"] != "0.7.0" {
		t.Fatalf("params: %#v", s.Params)
	}
	if s.Env["KEY"] != "value with # hash" || !s.Enabled || s.Ratio != 1e-3 {
		t.Fatalf("env/enabled/ratio: %+v", s)
	}
	if len(s.Matrix) != 2 || s.Matrix[1][1] != 4 {
		t.Fatalf("matrix: %v", s.Matrix)
	}
	if len(s.Tests) != 2 || s.Tests[0].Name != "clean" || len(s.Tests[0].Checks) != 2 || s.Tests[0].Checks[0]["min"] != 0.8 || s.Tests[0].Seeds[1] != 2 {
		t.Fatalf("tests: %+v", s.Tests)
	}
	if len(s.Tests[1].Checks) != 0 {
		t.Fatalf("empty list: %+v", s.Tests[1])
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]string{
		"name: a\ncomand: x\n":           `unknown field "comand" (did you mean "command"?)`,
		"name: a\nname: b\n":             `duplicate key "name"`,
		"name: a\n\tversion: b\n":        "tab used for indentation",
		"name: &x a\n":                   "anchors",
		"tests:\n  - name: a\n   x: 1\n": "indentation",
		"enabled: maybe\n":               "expected true or false",
		"timeout: 10 minutes\n":          "invalid duration",
	}
	for src, want := range cases {
		var s spec
		err := Unmarshal("bad.yaml", []byte(src), &s)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("source %q: want error containing %q, got %v", src, want, err)
		}
	}
}

func TestErrorHasLine(t *testing.T) {
	var s spec
	err := Unmarshal("x.yaml", []byte("name: a\n\n\ntags: [a\n"), &s)
	if err == nil || !strings.Contains(err.Error(), "x.yaml:4") {
		t.Fatalf("want line 4 in error, got %v", err)
	}
}

func TestMultilinePlain(t *testing.T) {
	var v struct {
		Doc  string `yaml:"doc"`
		Next string `yaml:"next"`
	}
	if err := Unmarshal("x", []byte("doc: Sort and index\n  a BAM file\n  for GATK\nnext: x\n"), &v); err != nil {
		t.Fatal(err)
	}
	if v.Doc != "Sort and index a BAM file for GATK" || v.Next != "x" {
		t.Fatalf("%+v", v)
	}
}
