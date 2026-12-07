// Package tools holds one folder per audited tool. Folders that contain Go
// files (custom checks/generators registered with pkg/sdk) are imported by
// hooks_gen.go so they are compiled into the bioaudit binary.
package tools

//go:generate go run ./_gen
