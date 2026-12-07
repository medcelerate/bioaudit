package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/medcelerate/bioaudit/internal/yamlx"
)

// CWLParam is a CWL input or output parameter.
type CWLParam struct {
	ID       string
	Type     string // File, Directory, string, int, File[], ... (without "?")
	Optional bool
	Default  bool // has a default value
}

// CWLDoc is the part of a CWL document bioaudit needs to wire it up.
type CWLDoc struct {
	Path    string
	Class   string
	Version string
	Inputs  []CWLParam
	Outputs []CWLParam
}

// Input finds an input parameter.
func (d *CWLDoc) Input(id string) (CWLParam, bool) {
	for _, p := range d.Inputs {
		if p.ID == id {
			return p, true
		}
	}
	return CWLParam{}, false
}

// Output finds an output parameter.
func (d *CWLDoc) Output(id string) (CWLParam, bool) {
	for _, p := range d.Outputs {
		if p.ID == id {
			return p, true
		}
	}
	return CWLParam{}, false
}

// ParseCWL reads the interface (class, inputs, outputs) of a CWL document in
// YAML or JSON. Packed documents ($graph) use the "#main" entry.
func ParseCWL(path string) (*CWLDoc, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var root *yamlx.Node
	if trimmed := strings.TrimSpace(string(data)); strings.HasPrefix(trimmed, "{") {
		var v any
		if err := json.Unmarshal(data, &v); err != nil {
			return nil, fmt.Errorf("%s: %v", path, err)
		}
		root = fromAny(v)
	} else {
		root, err = yamlx.Parse(path, data)
		if err != nil {
			return nil, err
		}
	}
	if g := root.Get("$graph"); g != nil && g.Kind == yamlx.SeqNode {
		var main *yamlx.Node
		for _, it := range g.Items {
			if id := it.Get("id"); id != nil && strings.TrimPrefix(id.Value, "#") == "main" {
				main = it
			}
		}
		if main == nil && len(g.Items) > 0 {
			main = g.Items[len(g.Items)-1]
		}
		if main == nil {
			return nil, fmt.Errorf("%s: empty $graph", path)
		}
		v := root.Get("cwlVersion")
		root = main
		if root.Get("cwlVersion") == nil && v != nil {
			root.Map["cwlVersion"] = v
		}
	}
	d := &CWLDoc{Path: path}
	if c := root.Get("class"); c != nil {
		d.Class = c.Value
	}
	if v := root.Get("cwlVersion"); v != nil {
		d.Version = v.Value
	}
	switch d.Class {
	case "CommandLineTool", "Workflow", "ExpressionTool":
	default:
		return nil, fmt.Errorf("%s: class must be CommandLineTool, Workflow or ExpressionTool (got %q)", path, d.Class)
	}
	if d.Inputs, err = cwlParams(root.Get("inputs")); err != nil {
		return nil, fmt.Errorf("%s: inputs: %v", path, err)
	}
	if d.Outputs, err = cwlParams(root.Get("outputs")); err != nil {
		return nil, fmt.Errorf("%s: outputs: %v", path, err)
	}
	return d, nil
}

func cwlParams(n *yamlx.Node) ([]CWLParam, error) {
	var out []CWLParam
	if n == nil || n.Kind == yamlx.NullNode {
		return nil, nil
	}
	add := func(id string, def *yamlx.Node) {
		p := CWLParam{ID: cwlShortID(id)}
		var typ *yamlx.Node
		if def != nil && def.Kind == yamlx.MapNode {
			typ = def.Get("type")
			p.Default = def.Get("default") != nil
		} else {
			typ = def
		}
		p.Type, p.Optional = cwlType(typ)
		out = append(out, p)
	}
	switch n.Kind {
	case yamlx.MapNode:
		for _, k := range n.Keys {
			add(k, n.Map[k])
		}
	case yamlx.SeqNode:
		for _, it := range n.Items {
			id := it.Get("id")
			if id == nil {
				return nil, fmt.Errorf("list entries need an id")
			}
			add(id.Value, it)
		}
	default:
		return nil, fmt.Errorf("expected a map or a list")
	}
	return out, nil
}

// cwlShortID turns "#main/reads" or "file.cwl#reads" into "reads".
func cwlShortID(id string) string {
	if i := strings.LastIndexAny(id, "#/"); i >= 0 {
		return id[i+1:]
	}
	return id
}

func cwlType(n *yamlx.Node) (string, bool) {
	if n == nil {
		return "Any", true
	}
	switch n.Kind {
	case yamlx.ScalarNode:
		t := n.Value
		if strings.HasSuffix(t, "?") {
			return strings.TrimSuffix(t, "?"), true
		}
		return t, false
	case yamlx.SeqNode: // union, e.g. ["null", File]
		var types []string
		opt := false
		for _, it := range n.Items {
			t, o := cwlType(it)
			if t == "null" {
				opt = true
				continue
			}
			opt = opt || o
			types = append(types, t)
		}
		return strings.Join(types, "|"), opt
	case yamlx.MapNode:
		if t := n.Get("type"); t != nil && t.Value == "array" {
			it, _ := cwlType(n.Get("items"))
			return it + "[]", false
		}
		if t := n.Get("type"); t != nil {
			return t.Value, false
		}
	}
	return "Any", false
}

func fromAny(v any) *yamlx.Node {
	switch x := v.(type) {
	case map[string]any:
		n := &yamlx.Node{Kind: yamlx.MapNode, Map: map[string]*yamlx.Node{}}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			n.Keys = append(n.Keys, k)
			n.Map[k] = fromAny(x[k])
		}
		return n
	case []any:
		n := &yamlx.Node{Kind: yamlx.SeqNode}
		for _, e := range x {
			n.Items = append(n.Items, fromAny(e))
		}
		return n
	case nil:
		return &yamlx.Node{Kind: yamlx.NullNode}
	case string:
		return &yamlx.Node{Kind: yamlx.ScalarNode, Value: x, Quoted: true}
	default:
		return &yamlx.Node{Kind: yamlx.ScalarNode, Value: fmt.Sprint(x)}
	}
}

// CWLPath resolves a step's CWL file against the tool folder.
func (t *Tool) CWLPath(st PrepareStep) string {
	if filepath.IsAbs(st.CWL.File) {
		return st.CWL.File
	}
	return filepath.Join(t.Dir, st.CWL.File)
}

// ValidateCWLStep checks a CWL prepare step against the CWL document.
func ValidateCWLStep(t *Tool, st PrepareStep) []error {
	var errs []error
	if st.CWL.File == "" {
		return []error{fmt.Errorf("cwl.file is required")}
	}
	d, err := ParseCWL(t.CWLPath(st))
	if err != nil {
		return []error{err}
	}
	for id := range st.CWL.Inputs {
		if _, ok := d.Input(id); !ok {
			errs = append(errs, fmt.Errorf("cwl.inputs.%s: %s has no input %q (inputs: %s)", id, filepath.Base(d.Path), id, ids(d.Inputs)))
		}
	}
	for _, p := range d.Inputs {
		if _, given := st.CWL.Inputs[p.ID]; !given && !p.Optional && !p.Default {
			errs = append(errs, fmt.Errorf("required CWL input %q (%s) is not set in cwl.inputs", p.ID, p.Type))
		}
	}
	for id := range st.CWL.Outputs {
		if _, ok := d.Output(id); !ok {
			errs = append(errs, fmt.Errorf("cwl.outputs.%s: %s has no output %q (outputs: %s)", id, filepath.Base(d.Path), id, ids(d.Outputs)))
		}
	}
	if len(st.CWL.Outputs) == 0 && len(d.Outputs) != 1 {
		errs = append(errs, fmt.Errorf("%s has %d outputs; map them with cwl.outputs: {cwl_output: input_name}", filepath.Base(d.Path), len(d.Outputs)))
	}
	return errs
}

func ids(ps []CWLParam) string {
	var s []string
	for _, p := range ps {
		s = append(s, p.ID)
	}
	return strings.Join(s, ", ")
}
