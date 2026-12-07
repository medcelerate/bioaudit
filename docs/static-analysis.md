# Static analysis

`bioaudit static <tool>` (or the static half of `bioaudit run`) fetches the
tool's source for the version being audited, scans it with the rule pack and
any external SARIF analyzers, and writes `static.sarif` next to the report
(uploadable to GitHub code scanning).

## Why regex rules with structure?

Generic linters know nothing about bioinformatics. The bugs that change
results are usually *domain* mistakes in syntactically fine code: the wrong
copy of the data, the wrong variance formula, an off-by-one coordinate, a
swallowed error. bioaudit's rules are regular expressions applied to code with
comments removed, scoped to a **line**, a **function** or a **file**, combined
with "must contain" and "must not contain" conditions. This is precise enough
to encode a provenance bug:

```yaml
- id: BIO-PROV-001
  title: Refit on raw counts in a module that also works with outlier-replaced counts
  severity: high
  languages: [python]
  scope: function
  file_has: ['counts_to_refit|replace_?counts|replaceCounts|\breplaced\b']   # module knows about replaced counts
  function_named: '(?i)shrink|wald|lrt|contrast|summary|results|refit|test'
  function_has: ['counts\s*=\s*self(\.dds)?\.X\b']                            # ...this function refits on raw .X
  function_lacks: ['counts_to_refit|replace_?counts|replaceCounts|\breplaced\b']   # ...without consulting them
```

On PyDESeq2 0.7.0 this produces exactly one high-severity finding, in
`lfc_shrink` (ds.py:427), and not in the LRT code path that correctly
substitutes the replaced counts.

## Rule fields

| Field | Description |
|---|---|
| `id`, `title` | required |
| `severity` | `critical`, `high`, `medium`, `low`, `info` |
| `languages` | `python`, `r`, `c`, `cpp`, `c-family`, `go`, `java`, `rust`, `javascript`, `julia`, `perl`, `shell`; empty = all |
| `scope` | `line` (default), `function`, `file` |
| `pattern` | line scope: the triggering regex. Other scopes: where to anchor the report |
| `unless` | line scope: skip lines that also match this |
| `file_has` / `file_lacks` | file-level gates (all must / none may match) |
| `function_has` / `function_lacks` | function body conditions |
| `function_named` | only functions whose name matches |
| `message`, `rationale`, `fix`, `references`, `tags` | shown in reports and SARIF |

Patterns use Go RE2 syntax (no look-around). Matches that start inside a string
literal are ignored for line rules; comments are always ignored.

Functions are recognized for Python (`def`, by indentation), R
(`name <- function(`, `setMethod(...)`, by braces) and C-family/Go/Java/JS
(by brace matching).

## Suppressing a finding

```python
y = np.std(values)  # bioaudit:ignore[NUM-003] population SD is intended here
```

A comment-only line directly above also works. Without `[IDs]` all rules are
suppressed for that line. Suppressed counts are reported.

## Rule packs

* Built-in: `internal/static/rules/*.yaml` (provenance, numeric/statistics,
  language traps, genomics conventions). List them with `bioaudit rules`.
* Per tool: `tools/<tool>/rules/*.yaml`, loaded automatically. See
  `tools/deseq2/rules/deseq2.yaml`.
* Extra folders: `static.rules: [path]` in tool.yaml or `bioaudit rules --dir`.

Turn rules off per tool with `static.disable: [ID, ...]`.

## External analyzers

Anything that writes SARIF can be plugged in:

```yaml
static:
  external:
    - name: semgrep
      command: semgrep --config p/python --sarif --output {{.OutFile}} {{.SourceDir}}
      optional: true
```

SARIF `error` maps to high, `warning` to medium and `note` to low.

## Findings across versions

Findings are fingerprinted by rule, file, function and the normalized code
line (not the line number), so lineage can tell when a finding first appeared
and in which version it disappeared, even as code moves around.
