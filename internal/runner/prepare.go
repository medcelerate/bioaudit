package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// prepareError is a failed prepare step; it is reported like a failed tool
// run (the tool chain rejected the input).
type prepareError struct {
	step string
	res  ExecResult
	err  error
}

func (e *prepareError) Error() string {
	if e.err != nil {
		return fmt.Sprintf("prepare step %q: %v", e.step, e.err)
	}
	return fmt.Sprintf("prepare step %q failed (exit %d)", e.step, e.res.ExitCode)
}

// prepare runs the tool's prepare steps on a set of input files, writing
// results under dir. It returns the new input map.
func (r *Runner) prepare(files map[string]string, dir string, params sdk.Args) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range files {
		out[k] = v
	}
	for i, st := range r.Tool.Prepare {
		sd := filepath.Join(dir, fmt.Sprintf("%d-%s", i+1, safeName(st.Name)))
		os.RemoveAll(sd)
		if err := os.MkdirAll(sd, 0o755); err != nil {
			return nil, err
		}
		switch {
		case st.Use != "":
			a, ok := sdk.LookupAdapter(st.Use)
			if !ok {
				return nil, &prepareError{step: st.Name, err: fmt.Errorf("unknown adapter %q", st.Use)}
			}
			from := st.From
			if from == "" {
				from = st.Name
			}
			src, ok := out[from]
			if !ok {
				return nil, &prepareError{step: st.Name, err: fmt.Errorf("adapter %s: no input %q", st.Use, from)}
			}
			p, err := a.Fn(&sdk.AdapterContext{Input: st.Name, Path: src, Dir: sd, Args: sdk.Args(st.Args)})
			if err != nil {
				return nil, &prepareError{step: st.Name, err: fmt.Errorf("%s: %v", st.Use, err),
					res: ExecResult{Command: "adapter " + st.Use, ExitCode: 1, StderrTail: err.Error()}}
			}
			out[st.Name] = p
		case st.Command != "":
			data := r.Tool.Data(r.Env.Version, r.Env.Dir)
			data.In, data.Params, data.WorkDir = out, params, sd
			data.Target = sd
			if st.Produces != "" {
				data.Target = filepath.Join(sd, st.Produces)
			}
			cmdline, err := spec.Render("prepare."+st.Name, st.Command, data)
			if err != nil {
				return nil, &prepareError{step: st.Name, err: err}
			}
			if r.Verbose {
				fmt.Fprintf(r.Log, "      prepare $ %s\n", cmdline)
			}
			timeout := st.Timeout
			if timeout == 0 {
				timeout = r.Tool.Timeout
			}
			res := r.Env.Run(cmdline, sd, filepath.Join(sd, "stdout.txt"), filepath.Join(sd, "stderr.txt"), timeout, mountsFor(out)...)
			if res.ExitCode != 0 || res.Err != "" {
				return nil, &prepareError{step: st.Name, res: res}
			}
			if _, err := os.Stat(data.Target); err != nil {
				return nil, &prepareError{step: st.Name, err: fmt.Errorf("command did not create %s", data.Target), res: res}
			}
			out[st.Name] = data.Target
		case st.CWL != nil:
			produced, res, err := r.runCWL(st, out, sd, params)
			if err != nil {
				return nil, &prepareError{step: st.Name, err: err, res: res}
			}
			for k, v := range produced {
				out[k] = v
			}
		}
	}
	return out, nil
}

// runCWL executes a CWL document with a CWL runner on the host (the runner
// manages containers itself via DockerRequirement). The tool environment's
// bin folder is put first on PATH for CWL tools without containers.
func (r *Runner) runCWL(st spec.PrepareStep, in map[string]string, dir string, params sdk.Args) (map[string]string, ExecResult, error) {
	doc, err := spec.ParseCWL(r.Tool.CWLPath(st))
	if err != nil {
		return nil, ExecResult{}, err
	}
	data := r.Tool.Data(r.Env.Version, r.Env.Dir)
	data.In, data.Params, data.WorkDir, data.Target = in, params, dir, dir
	job := map[string]any{}
	for id, v := range st.CWL.Inputs {
		p, _ := doc.Input(id)
		job[id], err = cwlValue(id, v, p, data)
		if err != nil {
			return nil, ExecResult{}, err
		}
	}
	jobFile := filepath.Join(dir, "job.json")
	b, _ := json.MarshalIndent(job, "", "  ")
	if err := os.WriteFile(jobFile, b, 0o644); err != nil {
		return nil, ExecResult{}, err
	}
	runner := st.CWL.Runner
	if runner == "" {
		runner = "cwltool"
	}
	if _, err := exec.LookPath(strings.Fields(runner)[0]); err != nil {
		return nil, ExecResult{}, fmt.Errorf("CWL runner %q not found (pip install cwltool, or set cwl.runner)", runner)
	}
	outDir := filepath.Join(dir, "out")
	os.MkdirAll(outDir, 0o755)
	args := append([]string{}, st.CWL.Args...)
	args = append(args, "--outdir", outDir, doc.Path, jobFile)
	cmdline := runner
	for _, a := range args {
		cmdline += " " + shellQuote(a)
	}
	env := map[string]string{}
	if r.Env.Dir != "" {
		env["PATH"] = filepath.Join(r.Env.Dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
		env["BIOAUDIT_ENV_DIR"] = r.Env.Dir
	}
	var stdout bytes.Buffer
	ef, _ := os.Create(filepath.Join(dir, "stderr.txt"))
	timeout := st.Timeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}
	res := runShell(cmdline, dir, env, &stdout, ef, timeout)
	ef.Close()
	os.WriteFile(filepath.Join(dir, "cwl-output.json"), stdout.Bytes(), 0o644)
	res.StderrTail = tailFile(filepath.Join(dir, "stderr.txt"), 25)
	if res.ExitCode != 0 || res.Err != "" {
		return nil, res, fmt.Errorf("CWL runner failed (exit %d)", res.ExitCode)
	}
	var outObj map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &outObj); err != nil {
		return nil, res, fmt.Errorf("CWL runner did not print an output object: %v", err)
	}
	mapping := st.CWL.Outputs
	if len(mapping) == 0 && len(doc.Outputs) == 1 {
		mapping = map[string]string{doc.Outputs[0].ID: st.Name}
	}
	produced := map[string]string{}
	for cwlID, name := range mapping {
		p, ok := cwlPath(outObj[cwlID])
		if !ok {
			return nil, res, fmt.Errorf("CWL output %q is missing or not a File/Directory", cwlID)
		}
		produced[name] = p
	}
	return produced, res, nil
}

func cwlValue(id string, v any, p spec.CWLParam, data spec.TemplateData) (any, error) {
	render := func(x any) (any, error) {
		s, ok := x.(string)
		if !ok {
			return x, nil
		}
		return spec.Render("cwl.inputs."+id, s, data)
	}
	wrap := func(x any, class string) (any, error) {
		rv, err := render(x)
		if err != nil {
			return nil, err
		}
		path, _ := rv.(string)
		abs, _ := filepath.Abs(path)
		return map[string]any{"class": class, "path": abs}, nil
	}
	base := strings.Split(p.Type, "|")[0]
	switch {
	case base == "File" || base == "Directory":
		return wrap(v, base)
	case strings.HasSuffix(base, "[]") && (strings.HasPrefix(base, "File") || strings.HasPrefix(base, "Directory")):
		class := strings.TrimSuffix(base, "[]")
		list, ok := v.([]any)
		if !ok {
			list = []any{v}
		}
		var out []any
		for _, it := range list {
			w, err := wrap(it, class)
			if err != nil {
				return nil, err
			}
			out = append(out, w)
		}
		return out, nil
	}
	return render(v)
}

func cwlPath(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	if p, ok := m["path"].(string); ok && p != "" {
		return p, true
	}
	if l, ok := m["location"].(string); ok {
		return strings.TrimPrefix(l, "file://"), true
	}
	return "", false
}

// mountsFor lists folders that must be visible inside a container: those
// holding input files outside the test folder (e.g. user datasets).
func mountsFor(files map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range files {
		d := p
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			d = filepath.Dir(p)
		}
		if abs, err := filepath.Abs(d); err == nil && !seen[abs] {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

// convertOutput runs an output's convert command, returning the new path.
func (r *Runner) convertOutput(o *spec.Output, path string) (string, error) {
	target := path + ".converted"
	data := r.Tool.Data(r.Env.Version, r.Env.Dir)
	data.Path, data.Target, data.WorkDir = path, target, filepath.Dir(path)
	cmdline, err := spec.Render("outputs."+o.Name+".convert", o.Convert.Command, data)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	res := r.Env.Run(cmdline, dir, filepath.Join(dir, o.Name+".convert.stdout"), filepath.Join(dir, o.Name+".convert.stderr"), r.Tool.Timeout)
	if res.ExitCode != 0 || res.Err != "" {
		return "", fmt.Errorf("convert failed (exit %d): %s", res.ExitCode, lastLines(res.StderrTail, 3))
	}
	if _, err := os.Stat(target); err != nil {
		return "", fmt.Errorf("convert did not write {{.Target}} (%s)", target)
	}
	return target, nil
}
