package yamlx

import (
	"fmt"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Unmarshaler lets a type decode itself from a Node.
type Unmarshaler interface {
	UnmarshalYAML(n *Node) error
}

// Unmarshal parses data and decodes it into v (a pointer). Unknown keys are
// errors, with a "did you mean" hint, so typos in spec files are caught early.
func Unmarshal(file string, data []byte, v any) error {
	n, err := Parse(file, data)
	if err != nil {
		return err
	}
	return Decode(file, n, v)
}

// UnmarshalFile reads and decodes a file.
func UnmarshalFile(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return Unmarshal(path, data, v)
}

// Decode decodes a parsed node into v.
func Decode(file string, n *Node, v any) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("yamlx: Decode needs a non-nil pointer")
	}
	d := &decoder{file: file}
	return d.decode(n, rv.Elem(), "")
}

type decoder struct{ file string }

func (d *decoder) errf(n *Node, path, format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	if path != "" {
		msg = path + ": " + msg
	}
	line := 0
	if n != nil {
		line = n.Line
	}
	return &Error{d.file, line, msg}
}

var durationType = reflect.TypeOf(time.Duration(0))

func (d *decoder) decode(n *Node, v reflect.Value, path string) error {
	if n == nil {
		return nil
	}
	if v.CanAddr() {
		if u, ok := v.Addr().Interface().(Unmarshaler); ok {
			if err := u.UnmarshalYAML(n); err != nil {
				return d.errf(n, path, "%v", err)
			}
			return nil
		}
	}
	if n.Kind == NullNode {
		v.Set(reflect.Zero(v.Type()))
		return nil
	}
	if v.Type() == durationType {
		if n.Kind != ScalarNode {
			return d.errf(n, path, "expected a duration like 30s or 10m")
		}
		dur, err := time.ParseDuration(n.Value)
		if err != nil {
			return d.errf(n, path, "invalid duration %q (use e.g. 90s, 10m, 1h)", n.Value)
		}
		v.SetInt(int64(dur))
		return nil
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		return d.decode(n, v.Elem(), path)
	case reflect.Interface:
		val := ToAny(n)
		if val == nil {
			v.Set(reflect.Zero(v.Type()))
		} else {
			v.Set(reflect.ValueOf(val))
		}
		return nil
	case reflect.String:
		if n.Kind != ScalarNode {
			return d.errf(n, path, "expected a text value, found a %s", n.Kind)
		}
		v.SetString(n.Value)
		return nil
	case reflect.Bool:
		b, ok := parseBool(n)
		if !ok {
			return d.errf(n, path, "expected true or false, found %q", n.Value)
		}
		v.SetBool(b)
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if n.Kind != ScalarNode {
			return d.errf(n, path, "expected an integer")
		}
		i, err := strconv.ParseInt(strings.ReplaceAll(n.Value, "_", ""), 0, 64)
		if err != nil {
			f, ferr := strconv.ParseFloat(n.Value, 64)
			if ferr != nil || f != float64(int64(f)) {
				return d.errf(n, path, "expected an integer, found %q", n.Value)
			}
			i = int64(f)
		}
		v.SetInt(i)
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if n.Kind != ScalarNode {
			return d.errf(n, path, "expected a non-negative integer")
		}
		i, err := strconv.ParseUint(n.Value, 0, 64)
		if err != nil {
			return d.errf(n, path, "expected a non-negative integer, found %q", n.Value)
		}
		v.SetUint(i)
		return nil
	case reflect.Float32, reflect.Float64:
		if n.Kind != ScalarNode {
			return d.errf(n, path, "expected a number")
		}
		f, err := parseFloat(n.Value)
		if err != nil {
			return d.errf(n, path, "expected a number, found %q", n.Value)
		}
		v.SetFloat(f)
		return nil
	case reflect.Slice:
		items := n.Items
		if n.Kind == ScalarNode { // allow a single value where a list is expected
			items = []*Node{n}
		} else if n.Kind != SeqNode {
			return d.errf(n, path, "expected a list, found a %s", n.Kind)
		}
		s := reflect.MakeSlice(v.Type(), len(items), len(items))
		for i, it := range items {
			if err := d.decode(it, s.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
		v.Set(s)
		return nil
	case reflect.Map:
		if n.Kind != MapNode {
			return d.errf(n, path, "expected a mapping (key: value), found a %s", n.Kind)
		}
		if v.Type().Key().Kind() != reflect.String {
			return d.errf(n, path, "unsupported map key type")
		}
		m := reflect.MakeMapWithSize(v.Type(), len(n.Keys))
		for _, k := range n.Keys {
			ev := reflect.New(v.Type().Elem()).Elem()
			if err := d.decode(n.Map[k], ev, join(path, k)); err != nil {
				return err
			}
			m.SetMapIndex(reflect.ValueOf(k).Convert(v.Type().Key()), ev)
		}
		v.Set(m)
		return nil
	case reflect.Struct:
		if n.Kind != MapNode {
			return d.errf(n, path, "expected a mapping (key: value), found a %s", n.Kind)
		}
		fields := structFields(v.Type())
		for _, k := range n.Keys {
			idx, ok := fields[k]
			if !ok {
				return d.errf(n.Map[k], path, "unknown field %q%s", k, suggest(k, fields))
			}
			if err := d.decode(n.Map[k], v.FieldByIndex(idx), join(path, k)); err != nil {
				return err
			}
		}
		return nil
	}
	return d.errf(n, path, "unsupported Go type %s", v.Type())
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

func structFields(t reflect.Type) map[string][]int {
	out := map[string][]int{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("yaml")
		name := strings.Split(tag, ",")[0]
		if name == "-" {
			continue
		}
		if strings.Contains(tag, "inline") && f.Type.Kind() == reflect.Struct {
			for k, idx := range structFields(f.Type) {
				out[k] = append([]int{i}, idx...)
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		out[name] = []int{i}
	}
	return out
}

func suggest(k string, fields map[string][]int) string {
	best, bestD := "", 1<<30
	for name := range fields {
		if dd := levenshtein(k, name); dd < bestD {
			best, bestD = name, dd
		}
	}
	if best != "" && bestD <= 3 {
		return fmt.Sprintf(" (did you mean %q?)", best)
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return fmt.Sprintf(" (allowed: %s)", strings.Join(names, ", "))
}

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func parseBool(n *Node) (bool, bool) {
	if n.Kind != ScalarNode {
		return false, false
	}
	switch strings.ToLower(n.Value) {
	case "true", "yes", "on":
		return true, true
	case "false", "no", "off":
		return false, true
	}
	return false, false
}

func parseFloat(s string) (float64, error) {
	switch strings.ToLower(s) {
	case ".inf", "+.inf", "inf":
		return strconv.ParseFloat("+Inf", 64)
	case "-.inf", "-inf":
		return strconv.ParseFloat("-Inf", 64)
	case ".nan", "nan":
		return strconv.ParseFloat("NaN", 64)
	}
	return strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
}

// ToAny converts a node to plain Go values: map[string]any, []any, string,
// int64, float64, bool or nil. Quoted scalars are always strings.
func ToAny(n *Node) any {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case NullNode:
		return nil
	case MapNode:
		m := make(map[string]any, len(n.Keys))
		for _, k := range n.Keys {
			m[k] = ToAny(n.Map[k])
		}
		return m
	case SeqNode:
		s := make([]any, len(n.Items))
		for i, it := range n.Items {
			s[i] = ToAny(it)
		}
		return s
	}
	if n.Quoted {
		return n.Value
	}
	if b, ok := parseBool(n); ok && (n.Value == "true" || n.Value == "false") {
		return b
	}
	if i, err := strconv.ParseInt(n.Value, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(n.Value, 64); err == nil && !strings.HasSuffix(n.Value, ".") {
		// Keep version-like strings ("1.10", "0.7.0") as text when they would
		// lose information as a float.
		if strconv.FormatFloat(f, 'f', -1, 64) == n.Value || strings.ContainsAny(n.Value, "eE") {
			return f
		}
		return n.Value
	}
	return n.Value
}
