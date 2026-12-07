// Package runner provisions tool environments (one per version), executes
// tool commands and runs dynamic tests against mock or user data.
package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/medcelerate/bioaudit/internal/spec"
)

// Env is a ready-to-use installation of one tool version.
type Env struct {
	Tool    *spec.Tool `json:"-"`
	Version string     `json:"version"`
	// Detected is the version reported by the tool itself (versions.detect).
	Detected string `json:"detected,omitempty"`
	Kind     string `json:"kind"`
	Dir      string `json:"env_dir,omitempty"`
	Image    string `json:"image,omitempty"`
	Reused   bool   `json:"reused"`
	SetupLog string `json:"setup_log,omitempty"`
}

// Prepare provisions the environment for a version. Setup environments are
// cached in workRoot/envs/<tool>/<version> and rebuilt when the setup
// commands change.
func Prepare(t *spec.Tool, version, workRoot string, log io.Writer) (*Env, error) {
	e := &Env{Tool: t, Version: version, Kind: t.Environment.Kind}
	data := t.Data(version, "")
	switch e.Kind {
	case "setup", "conda":
		if version == "" {
			return nil, fmt.Errorf("environment.kind %s needs a version (set versions.default or pass --version)", e.Kind)
		}
		setup := t.Environment.Setup
		if e.Kind == "conda" {
			cmd, err := condaCreate(t, data, log)
			if err != nil {
				return nil, err
			}
			setup = append([]string{cmd}, setup...)
		}
		dir, err := filepath.Abs(filepath.Join(workRoot, "envs", t.Name, safeName(version)))
		if err != nil {
			return nil, err
		}
		e.Dir = dir
		data.EnvDir = dir
		h := sha256.New()
		for i, s := range setup { // hash the rendered commands of this version
			c, err := spec.Render(fmt.Sprintf("environment.setup[%d]", i), s, data)
			if err != nil {
				return nil, err
			}
			h.Write([]byte(c + "\n"))
		}
		stamp := hex.EncodeToString(h.Sum(nil))
		marker := filepath.Join(dir, ".bioaudit-ready")
		if b, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(b)) == stamp {
			e.Reused = true
		} else {
			os.RemoveAll(dir)
			// micromamba refuses an existing non-conda prefix, so a conda
			// environment is created by its setup step and logged beside it
			cwd, logPath := dir, filepath.Join(dir, "setup.log")
			if e.Kind == "conda" {
				cwd, logPath = filepath.Dir(dir), dir+".setup.log"
			}
			if err := os.MkdirAll(cwd, 0o755); err != nil {
				return nil, err
			}
			lf, err := os.Create(logPath)
			if err != nil {
				return nil, err
			}
			e.SetupLog = logPath
			for i, s := range setup {
				cmdline, err := spec.Render(fmt.Sprintf("environment.setup[%d]", i), s, data)
				if err != nil {
					lf.Close()
					return nil, err
				}
				fmt.Fprintf(log, "    setup: %s\n", cmdline)
				fmt.Fprintf(lf, "$ %s\n", cmdline)
				res := runShell(cmdline, cwd, t.Environment.Env, io.MultiWriter(lf), io.MultiWriter(lf), 60*time.Minute)
				if res.ExitCode != 0 || res.Err != "" {
					lf.Close()
					return e, fmt.Errorf("setup step %d failed (exit %d %s); see %s:\n%s", i+1, res.ExitCode, res.Err, logPath, tailFile(logPath, 15))
				}
			}
			lf.Close()
			if err := os.WriteFile(marker, []byte(stamp+"\n"), 0o644); err != nil {
				return nil, err
			}
		}
	case "docker":
		img, err := spec.Render("environment.image", t.Environment.Image, data)
		if err != nil {
			return nil, err
		}
		e.Image = img
		if _, err := exec.LookPath("docker"); err != nil {
			return nil, fmt.Errorf("environment.kind docker but docker is not installed")
		}
		var out bytes.Buffer
		if runCmd(exec.Command("docker", "image", "inspect", img), io.Discard, io.Discard, time.Minute).ExitCode != 0 {
			fmt.Fprintf(log, "    docker pull %s\n", img)
			res := runCmd(exec.Command("docker", "pull", "--quiet", img), &out, &out, 30*time.Minute)
			if res.ExitCode != 0 {
				return nil, fmt.Errorf("docker pull %s failed: %s", img, strings.TrimSpace(out.String()))
			}
		}
		if len(t.Environment.Setup) > 0 {
			derived, reused, err := buildDerivedImage(t, img, data, log)
			if err != nil {
				return e, err
			}
			e.Image, e.Reused = derived, reused
		}
	case "host":
	}
	tdata := t.Data(version, e.Dir)
	if t.Environment.Check != "" {
		cmdline, err := spec.Render("environment.check", t.Environment.Check, tdata)
		if err != nil {
			return nil, err
		}
		var out bytes.Buffer
		res := e.exec(cmdline, t.Dir, &out, &out, RunOptions{Timeout: 5 * time.Minute})
		if res.ExitCode != 0 || res.Err != "" {
			return e, fmt.Errorf("environment check failed (%s): %s", cmdline, lastLines(out.String(), 10))
		}
	}
	if d := t.Versions.Detect; d != nil && d.Command != "" {
		cmdline, err := spec.Render("versions.detect.command", d.Command, tdata)
		if err == nil {
			var out bytes.Buffer
			e.exec(cmdline, t.Dir, &out, &out, RunOptions{Timeout: 2 * time.Minute})
			re, rerr := regexp.Compile(d.Regex)
			if rerr == nil {
				if m := re.FindStringSubmatch(out.String()); len(m) > 1 {
					e.Detected = m[1]
				}
			}
		}
		if e.Version == "" {
			e.Version = e.Detected
		}
		if e.Version == "" {
			e.Version = "unknown"
		}
	}
	if e.Version == "" {
		e.Version = "unversioned"
	}
	return e, nil
}

// buildDerivedImage runs the setup commands inside the base image once and
// commits the result as bioaudit/<tool>:<version>-<hash>, reused afterwards.
func buildDerivedImage(t *spec.Tool, base string, data spec.TemplateData, log io.Writer) (string, bool, error) {
	var cmds []string
	for i, s := range t.Environment.Setup {
		c, err := spec.Render(fmt.Sprintf("environment.setup[%d]", i), s, data)
		if err != nil {
			return "", false, err
		}
		cmds = append(cmds, c)
	}
	h := sha256.Sum256([]byte(base + "\n" + strings.Join(cmds, "\n")))
	tag := fmt.Sprintf("bioaudit/%s:%s-%s", safeName(t.Name), strings.ToLower(safeName(data.Version)), hex.EncodeToString(h[:])[:12])
	if runCmd(exec.Command("docker", "image", "inspect", tag), io.Discard, io.Discard, time.Minute).ExitCode == 0 {
		return tag, true, nil
	}
	name := "bioaudit-setup-" + hex.EncodeToString(h[:])[:12]
	exec.Command("docker", "rm", "-f", name).Run()
	script := "set -e\n" + strings.Join(cmds, "\n")
	fmt.Fprintf(log, "    building %s from %s\n", tag, base)
	var out bytes.Buffer
	res := runCmd(exec.Command("docker", "run", "--name", name, "--entrypoint", "", base, "bash", "-c", script), &out, &out, 90*time.Minute)
	if res.ExitCode != 0 {
		exec.Command("docker", "rm", "-f", name).Run()
		return "", false, fmt.Errorf("docker setup failed (exit %d):\n%s", res.ExitCode, lastLines(out.String(), 25))
	}
	defer exec.Command("docker", "rm", "-f", name).Run()
	if out2, err := exec.Command("docker", "commit", name, tag).CombinedOutput(); err != nil {
		return "", false, fmt.Errorf("docker commit: %v: %s", err, out2)
	}
	return tag, false, nil
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeName(s string) string { return unsafeName.ReplaceAllString(s, "_") }

// ExecResult describes one process execution.
type ExecResult struct {
	Command  string        `json:"command"`
	ExitCode int           `json:"exit_code"`
	Duration time.Duration `json:"duration_ns"`
	MaxRSSKB int64         `json:"max_rss_kb,omitempty"`
	TimedOut bool          `json:"timed_out,omitempty"`
	Err      string        `json:"error,omitempty"`
	Stdout   string        `json:"stdout_file,omitempty"`
	Stderr   string        `json:"stderr_file,omitempty"`
	// StderrTail is the end of standard error, for reports.
	StderrTail string `json:"stderr_tail,omitempty"`
	// Signal is the terminating signal (e.g. 11 SIGSEGV, 6 SIGABRT) when the
	// process was killed by one; 0 otherwise.
	Signal int `json:"signal,omitempty"`
	// NetworkTargets lists outbound (non-loopback) connect attempts observed
	// via strace, as "ip:port"; NetObserved says whether observation ran.
	NetworkTargets []string `json:"network_targets,omitempty"`
	NetObserved    bool     `json:"net_observed,omitempty"`
}

// RunOptions tunes a monitored execution (used by the fuzzer and the egress
// probe). The zero value behaves like a plain Run with the given timeout.
type RunOptions struct {
	Timeout       time.Duration
	MaxMemoryKB   int64    // ulimit -v (address space); 0 = unlimited. mmap-heavy tools dislike this.
	MaxOutputKB   int64    // ulimit -f; 0 = unlimited
	DetectNetwork bool     // wrap with strace and record outbound connections (host/setup only)
	Mounts        []string // extra docker mounts
}

// Run executes a tool command in workDir, capturing stdout/stderr to files.
// Extra mount folders (docker) make inputs outside workDir visible.
func (e *Env) Run(cmdline, workDir, stdoutPath, stderrPath string, timeout time.Duration, mounts ...string) ExecResult {
	so, err1 := os.Create(stdoutPath)
	se, err2 := os.Create(stderrPath)
	if err := errors.Join(err1, err2); err != nil {
		return ExecResult{Command: cmdline, ExitCode: -1, Err: err.Error()}
	}
	res := e.exec(cmdline, workDir, so, se, RunOptions{Timeout: timeout, Mounts: mounts})
	so.Close()
	se.Close()
	res.Stdout, res.Stderr = stdoutPath, stderrPath
	res.StderrTail = tailFile(stderrPath, 25)
	return res
}

// RunRaw is Run with explicit options (resource limits, egress observation).
func (e *Env) RunRaw(cmdline, workDir, stdoutPath, stderrPath string, opt RunOptions) ExecResult {
	so, err1 := os.Create(stdoutPath)
	se, err2 := os.Create(stderrPath)
	if err := errors.Join(err1, err2); err != nil {
		return ExecResult{Command: cmdline, ExitCode: -1, Err: err.Error()}
	}
	res := e.exec(cmdline, workDir, so, se, opt)
	so.Close()
	se.Close()
	res.Stdout, res.Stderr = stdoutPath, stderrPath
	res.StderrTail = tailFile(stderrPath, 40)
	return res
}

func (e *Env) exec(cmdline, workDir string, stdout, stderr io.Writer, opt RunOptions) ExecResult {
	extra := map[string]string{}
	for k, v := range e.Tool.Environment.Env {
		extra[k] = v
	}
	extra["BIOAUDIT_TOOL"] = e.Tool.Name
	extra["BIOAUDIT_VERSION"] = e.Version
	if e.Dir != "" {
		extra["BIOAUDIT_ENV_DIR"] = e.Dir
	}
	if e.Kind == "conda" {
		extra["PATH"] = filepath.Join(e.Dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
		extra["CONDA_PREFIX"] = e.Dir
	}
	if e.Kind == "docker" {
		args := []string{"run", "--rm", "-i", "-v", workDir + ":" + workDir, "-v", e.Tool.Dir + ":" + e.Tool.Dir + ":ro", "-w", workDir, "-e", "HOME=/tmp"}
		for _, m := range opt.Mounts {
			if m != workDir && !strings.HasPrefix(m, workDir+string(os.PathSeparator)) && !strings.HasPrefix(m, e.Tool.Dir) {
				args = append(args, "-v", m+":"+m+":ro")
			}
		}
		if uid := os.Getuid(); uid >= 0 {
			args = append(args, "--user", fmt.Sprintf("%d:%d", uid, os.Getgid()))
		}
		for k, v := range extra {
			args = append(args, "-e", k+"="+v)
		}
		args = append(args, "--entrypoint", "", e.Image, "sh", "-c", cmdline)
		r := runCmd(exec.Command("docker", args...), stdout, stderr, opt.Timeout)
		r.Command = cmdline
		return r // network/limit observation not applied to docker
	}
	return runShellOpt(cmdline, workDir, extra, stdout, stderr, opt)
}

func runShell(cmdline, dir string, env map[string]string, stdout, stderr io.Writer, timeout time.Duration) ExecResult {
	return runShellOpt(cmdline, dir, env, stdout, stderr, RunOptions{Timeout: timeout})
}

func runShellOpt(cmdline, dir string, env map[string]string, stdout, stderr io.Writer, opt RunOptions) ExecResult {
	inner := cmdline
	var prefix string
	if opt.MaxMemoryKB > 0 {
		prefix += fmt.Sprintf("ulimit -v %d 2>/dev/null; ", opt.MaxMemoryKB)
	}
	if opt.MaxOutputKB > 0 {
		prefix += fmt.Sprintf("ulimit -f %d 2>/dev/null; ", opt.MaxOutputKB)
	}
	if prefix != "" {
		inner = prefix + "exec bash -o pipefail -c " + shellQuote(cmdline)
	}
	var cmd *exec.Cmd
	var tracePath string
	straceOK := false
	if opt.DetectNetwork {
		if straceBin, err := exec.LookPath("strace"); err == nil {
			straceOK = true
			tracePath = filepath.Join(dir, ".bioaudit-net."+fmt.Sprint(time.Now().UnixNano())+".strace")
			cmd = exec.Command(straceBin, "-f", "-qq", "-y", "-e", "trace=connect", "-o", tracePath,
				"bash", "-o", "pipefail", "-c", inner)
		}
	}
	if cmd == nil {
		cmd = exec.Command("bash", "-o", "pipefail", "-c", inner)
	}
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	r := runCmd(cmd, stdout, stderr, opt.Timeout)
	r.Command = cmdline
	if opt.DetectNetwork {
		r.NetObserved = straceOK
		if straceOK {
			r.NetworkTargets = parseConnects(tracePath)
			os.Remove(tracePath)
		}
	}
	return r
}

var reInet = regexp.MustCompile(`inet_addr\("([^"]+)"\)`)
var reInet6 = regexp.MustCompile(`inet_pton\(AF_INET6, "([^"]+)"`)
var rePort = regexp.MustCompile(`htons\((\d+)\)`)

// parseConnects extracts outbound (non-loopback) connect() targets from an
// strace log. Loopback and AF_UNIX connections (the egress proxy, DNS to
// 127.0.0.53, local sockets) are ignored.
func parseConnects(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, "AF_INET") {
			continue
		}
		var ip string
		if m := reInet.FindStringSubmatch(line); m != nil {
			ip = m[1]
		} else if m := reInet6.FindStringSubmatch(line); m != nil {
			ip = m[1]
		} else {
			continue
		}
		if ip == "" || strings.HasPrefix(ip, "127.") || ip == "::1" || ip == "0.0.0.0" || ip == "::" {
			continue
		}
		port := ""
		if m := rePort.FindStringSubmatch(line); m != nil {
			port = ":" + m[1]
		}
		t := ip + port
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func runCmd(cmd *exec.Cmd, stdout, stderr io.Writer, timeout time.Duration) ExecResult {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	setProcessGroup(cmd)
	start := time.Now()
	r := ExecResult{Command: strings.Join(cmd.Args, " ")}
	if err := cmd.Start(); err != nil {
		r.ExitCode, r.Err = -1, err.Error()
		return r
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		killGroup(cmd)
		err = <-done
		r.TimedOut = true
		r.Err = fmt.Sprintf("timed out after %s", timeout)
	}
	r.Duration = time.Since(start)
	r.MaxRSSKB = maxRSS(cmd)
	if cmd.ProcessState != nil {
		r.ExitCode = cmd.ProcessState.ExitCode()
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			r.Signal = int(ws.Signal())
		}
	}
	if err != nil && r.Err == "" {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			r.Err = err.Error()
		}
	}
	return r
}

func tailFile(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return lastLines(string(data), n)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > 4000 {
		out = out[len(out)-4000:]
	}
	return out
}
