cwlVersion: v1.2
class: CommandLineTool
doc: Count alignment records
  (lines not starting with @).
baseCommand: [awk, '!/^@/ {n++} END {print n}']
stdout: count.txt
inputs:
  sam:
    type: File
    inputBinding: {position: 1}
outputs:
  count:
    type: stdout
