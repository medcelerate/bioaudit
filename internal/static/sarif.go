package static

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// SARIF 2.1.0 (subset) - the interchange format understood by GitHub code
// scanning, Semgrep, ruff, cppcheck (via converters), CodeQL and others.
type sarifLog struct {
	Schema  string     `json:"$schema,omitempty"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri,omitempty"`
	Rules          []sarifRule `json:"rules,omitempty"`
}

type sarifRule struct {
	ID               string            `json:"id"`
	Name             string            `json:"name,omitempty"`
	ShortDescription *sarifText        `json:"shortDescription,omitempty"`
	FullDescription  *sarifText        `json:"fullDescription,omitempty"`
	HelpURI          string            `json:"helpUri,omitempty"`
	Properties       map[string]any    `json:"properties,omitempty"`
	DefaultConfig    map[string]string `json:"defaultConfiguration,omitempty"`
}

type sarifText struct {
	Text string `json:"text"`
}

type sarifResult struct {
	RuleID              string            `json:"ruleId"`
	Level               string            `json:"level,omitempty"`
	Message             sarifText         `json:"message"`
	Locations           []sarifLocation   `json:"locations,omitempty"`
	PartialFingerprints map[string]string `json:"partialFingerprints,omitempty"`
	Properties          map[string]any    `json:"properties,omitempty"`
}

type sarifLocation struct {
	PhysicalLocation struct {
		ArtifactLocation struct {
			URI string `json:"uri"`
		} `json:"artifactLocation"`
		Region struct {
			StartLine int `json:"startLine,omitempty"`
		} `json:"region"`
	} `json:"physicalLocation"`
}

func sarifLevel(sev string) string {
	switch sev {
	case "critical", "high":
		return "error"
	case "medium":
		return "warning"
	}
	return "note"
}

// WriteSARIF writes findings as SARIF 2.1.0.
func WriteSARIF(path string, findings []Finding, rules []*Rule) error {
	run := sarifRun{Tool: sarifTool{Driver: sarifDriver{Name: "bioaudit", InformationURI: "https://github.com/medcelerate/bioaudit"}}}
	used := map[string]bool{}
	for _, f := range findings {
		used[f.RuleID] = true
	}
	for _, r := range rules {
		if !used[r.ID] {
			continue
		}
		sr := sarifRule{ID: r.ID, Name: r.ID, ShortDescription: &sarifText{r.Title},
			Properties:    map[string]any{"tags": r.Tags, "security-severity": nil},
			DefaultConfig: map[string]string{"level": sarifLevel(r.Severity)}}
		delete(sr.Properties, "security-severity")
		if r.Rationale != "" {
			sr.FullDescription = &sarifText{r.Rationale}
		}
		if len(r.References) > 0 {
			sr.HelpURI = r.References[0]
		}
		run.Tool.Driver.Rules = append(run.Tool.Driver.Rules, sr)
	}
	for _, f := range findings {
		if f.Analyzer != "bioaudit" {
			continue
		}
		res := sarifResult{RuleID: f.RuleID, Level: sarifLevel(f.Severity), Message: sarifText{f.Message},
			PartialFingerprints: map[string]string{"bioaudit/v1": f.Fingerprint}}
		var loc sarifLocation
		loc.PhysicalLocation.ArtifactLocation.URI = f.File
		loc.PhysicalLocation.Region.StartLine = f.Line
		res.Locations = []sarifLocation{loc}
		run.Results = append(run.Results, res)
	}
	if run.Results == nil {
		run.Results = []sarifResult{}
	}
	log := sarifLog{Schema: "https://json.schemastore.org/sarif-2.1.0.json", Version: "2.1.0", Runs: []sarifRun{run}}
	data, err := json.MarshalIndent(log, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// ReadSARIF imports findings produced by an external analyzer. Paths are
// made relative to root when possible.
func ReadSARIF(data []byte, analyzer, root string) ([]Finding, error) {
	var log sarifLog
	if err := json.Unmarshal(data, &log); err != nil {
		return nil, fmt.Errorf("%s: not valid SARIF: %w", analyzer, err)
	}
	var out []Finding
	for _, run := range log.Runs {
		titles := map[string]string{}
		for _, r := range run.Tool.Driver.Rules {
			if r.ShortDescription != nil {
				titles[r.ID] = r.ShortDescription.Text
			}
		}
		name := analyzer
		if name == "" {
			name = run.Tool.Driver.Name
		}
		for _, r := range run.Results {
			f := Finding{RuleID: r.RuleID, Message: r.Message.Text, Analyzer: name, Title: titles[r.RuleID]}
			if f.Title == "" {
				f.Title = firstLine(r.Message.Text)
			}
			switch r.Level {
			case "error":
				f.Severity = "high"
			case "warning", "":
				f.Severity = "medium"
			default:
				f.Severity = "low"
			}
			if len(r.Locations) > 0 {
				uri := r.Locations[0].PhysicalLocation.ArtifactLocation.URI
				uri = strings.TrimPrefix(uri, "file://")
				if root != "" {
					uri = strings.TrimPrefix(strings.TrimPrefix(uri, root), "/")
				}
				f.File = uri
				f.Line = r.Locations[0].PhysicalLocation.Region.StartLine
			}
			f.Fingerprint = fingerprint(name, f.RuleID, f.File, f.Message)
			out = append(out, f)
		}
	}
	return out, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}
