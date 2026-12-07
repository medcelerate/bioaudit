package static

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/internal/spec"
)

var unsafeRef = regexp.MustCompile(`[^A-Za-z0-9._/@+-]`)

// FetchSource returns a directory with the tool's source for a version.
// Git sources are cloned once per ref into cacheDir.
func FetchSource(t *spec.Tool, version, envDir, cacheDir string) (string, string, error) {
	src := t.Source
	if src == nil {
		return "", "", fmt.Errorf("no `source:` in %s", t.File)
	}
	data := t.Data(version, envDir)
	if src.Path != "" {
		p, err := spec.Render("source.path", src.Path, data)
		if err != nil {
			return "", "", err
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(t.Dir, p)
		}
		matches, _ := filepath.Glob(p)
		if len(matches) == 0 {
			return "", "", fmt.Errorf("source path %s does not exist (is the environment for version %s set up?)", p, version)
		}
		return matches[0], "path " + matches[0], nil
	}
	ref := src.Ref
	if r, ok := src.Refs[version]; ok {
		ref = r
	} else {
		for pat, r := range src.Refs { // glob keys, e.g. "1.50.*"
			if ok, _ := filepath.Match(pat, version); ok {
				ref = r
				break
			}
		}
	}
	ref, err := spec.Render("source.ref", ref, data)
	if err != nil {
		return "", "", err
	}
	if unsafeRef.MatchString(ref) {
		return "", "", fmt.Errorf("unsafe git ref %q", ref)
	}
	gitURL, err := spec.Render("source.git", src.Git, data)
	if err != nil {
		return "", "", err
	}
	key := ref
	if key == "" {
		key = "HEAD"
	}
	absCache, err := filepath.Abs(cacheDir) // git runs in another folder: paths must be absolute
	if err != nil {
		return "", "", err
	}
	if gitURL != src.Git { // templated URL: keep checkouts of different repos apart
		key = strings.NewReplacer("https://", "", "/", "_", ":", "_").Replace(gitURL) + "@" + key
	}
	dir := filepath.Join(absCache, "src", t.Name, strings.ReplaceAll(key, "/", "_"))
	if _, err := os.Stat(filepath.Join(dir, ".bioaudit-ok")); err == nil {
		return dir, describe(gitURL, ref, dir), nil
	}
	os.RemoveAll(dir)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", "", err
	}
	run := func(dir string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	parent := filepath.Dir(dir)
	var cerr error
	sparse := []string{}
	if len(src.Sparse) > 0 {
		sparse = []string{"--filter=blob:none", "--sparse"}
	}
	if ref == "" {
		cerr = run(parent, append(append([]string{"clone", "--quiet", "--depth", "1"}, sparse...), gitURL, dir)...)
	} else {
		cerr = run(parent, append(append([]string{"clone", "--quiet", "--depth", "1", "--branch", ref}, sparse...), gitURL, dir)...)
		if cerr != nil { // maybe a commit hash or "v"-less tag
			os.RemoveAll(dir)
			os.MkdirAll(dir, 0o755)
			if err := run(dir, "init", "--quiet"); err != nil {
				return "", "", err
			}
			if err := run(dir, "fetch", "--quiet", "--depth", "1", gitURL, ref); err != nil {
				return "", "", fmt.Errorf("could not fetch %s at %q: %v (first attempt: %v)", gitURL, ref, err, cerr)
			}
			cerr = run(dir, "checkout", "--quiet", "FETCH_HEAD")
		}
	}
	if cerr == nil && len(src.Sparse) > 0 {
		cerr = run(dir, append([]string{"sparse-checkout", "set"}, src.Sparse...)...)
	}
	if cerr != nil {
		return "", "", cerr
	}
	os.WriteFile(filepath.Join(dir, ".bioaudit-ok"), nil, 0o644)
	return dir, describe(gitURL, ref, dir), nil
}

func describe(url, ref, dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	commit := ""
	if err == nil {
		commit = " @ " + strings.TrimSpace(string(out))
	}
	if ref == "" {
		ref = "default branch"
	}
	return fmt.Sprintf("%s (%s%s)", url, ref, commit)
}

// RunExternal runs an external analyzer that emits SARIF (to OutFile or to
// stdout) and imports its findings.
func RunExternal(ext spec.External, t *spec.Tool, srcDir, workDir string) ([]Finding, string, error) {
	out := filepath.Join(workDir, "external-"+ext.Name+".sarif")
	td := t.Data(t.Versions.Default, "")
	td.SourceDir, td.OutFile, td.WorkDir = srcDir, out, workDir
	cmdline, err := spec.Render("static.external."+ext.Name, ext.Command, td)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", cmdline)
	cmd.Dir = srcDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	data, ferr := os.ReadFile(out)
	if ferr != nil {
		data = stdout.Bytes()
	}
	if len(bytes.TrimSpace(data)) == 0 {
		if runErr != nil {
			return nil, cmdline, fmt.Errorf("%s failed: %v: %s", ext.Name, runErr, firstLine(stderr.String()))
		}
		return nil, cmdline, nil
	}
	// Many linters exit non-zero when they find something; that is fine.
	fs, err := ReadSARIF(data, ext.Name, srcDir)
	return fs, cmdline, err
}
