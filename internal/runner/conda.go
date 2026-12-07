package runner

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/internal/spec"
)

// MicromambaVersion is the micromamba release used for environment.kind conda.
var MicromambaVersion = "2.0.5-0"

// CacheDir is where bioaudit keeps tools it bootstraps (micromamba and its
// package cache): $BIOAUDIT_CACHE, else ~/.cache/bioaudit.
func CacheDir() string {
	if d := os.Getenv("BIOAUDIT_CACHE"); d != "" {
		return d
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "bioaudit")
	}
	return filepath.Join(os.TempDir(), "bioaudit-cache")
}

// micromamba returns a micromamba binary: one on PATH, or a cached download.
func micromamba(log io.Writer) (string, error) {
	if p, err := exec.LookPath("micromamba"); err == nil {
		return p, nil
	}
	dst := filepath.Join(CacheDir(), "micromamba")
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	arch := map[string]string{"amd64": "linux-64", "arm64": "linux-aarch64"}[runtime.GOARCH]
	if runtime.GOOS == "darwin" {
		arch = map[string]string{"amd64": "osx-64", "arm64": "osx-arm64"}[runtime.GOARCH]
	}
	if arch == "" || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		return "", fmt.Errorf("environment.kind conda: no micromamba build for %s/%s; install micromamba and put it on PATH", runtime.GOOS, runtime.GOARCH)
	}
	url := fmt.Sprintf("https://github.com/mamba-org/micromamba-releases/releases/download/%s/micromamba-%s", MicromambaVersion, arch)
	fmt.Fprintf(log, "    downloading micromamba %s\n", MicromambaVersion)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	cl := &http.Client{Timeout: 5 * time.Minute}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := cl.Get(url)
		if err == nil && resp.StatusCode != 200 {
			err = fmt.Errorf("HTTP %s", resp.Status)
			resp.Body.Close()
		}
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
			continue
		}
		tmp := dst + ".tmp"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			resp.Body.Close()
			return "", err
		}
		_, err = io.Copy(f, resp.Body)
		resp.Body.Close()
		f.Close()
		if err != nil {
			lastErr = err
			continue
		}
		return dst, os.Rename(tmp, dst)
	}
	return "", fmt.Errorf("downloading micromamba from %s: %v", url, lastErr)
}

// condaCreate returns the setup command that creates the conda environment.
func condaCreate(t *spec.Tool, data spec.TemplateData, log io.Writer) (string, error) {
	mm, err := micromamba(log)
	if err != nil {
		return "", err
	}
	chans := t.Environment.Channels
	if len(chans) == 0 {
		chans = []string{"conda-forge", "bioconda"}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "MAMBA_ROOT_PREFIX=%s %s create --yes --quiet -p {{.EnvDir}} --override-channels --channel-priority strict",
		shellQuote(filepath.Join(CacheDir(), "mamba")), shellQuote(mm))
	for _, c := range chans {
		b.WriteString(" -c " + shellQuote(c))
	}
	for i, p := range t.Environment.Packages {
		r, err := spec.Render(fmt.Sprintf("environment.packages[%d]", i), p, data)
		if err != nil {
			return "", err
		}
		b.WriteString(" " + shellQuote(r))
	}
	return b.String(), nil
}
