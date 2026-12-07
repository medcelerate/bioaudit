// Command _gen regenerates tools/hooks_gen.go. Run via `go generate ./tools`.
package main

import (
	"fmt"
	"os"

	"github.com/medcelerate/bioaudit/internal/scaffold"
)

func main() {
	dir := "."
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	changed, pkgs, err := scaffold.GenerateHooks(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("hooks_gen.go: %d hook package(s), changed=%v\n", len(pkgs), changed)
}
