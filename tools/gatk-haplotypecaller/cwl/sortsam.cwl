#!/usr/bin/env cwl-runner
# Coordinate-sort reads and index them with GATK's bundled Picard SortSam.
# Used by tool.yaml as a CWL pre-processor; any CWL runner can execute it.
cwlVersion: v1.2
class: CommandLineTool
doc: Sort a SAM/BAM by coordinate with GATK (Picard) SortSam
  and write the .bai index next to the BAM.
baseCommand: [gatk, SortSam]
arguments:
  - {prefix: -O, valueFrom: reads.bam}
  - {prefix: --SORT_ORDER, valueFrom: coordinate}
  - {prefix: --CREATE_INDEX, valueFrom: "true"}
  - {prefix: --VALIDATION_STRINGENCY, valueFrom: STRICT}
inputs:
  reads:
    type: File
    doc: SAM or BAM with read groups
    inputBinding: {prefix: -I}
  java_options:
    type: string?
    default: "-Xmx1g"
    inputBinding: {prefix: --java-options, position: -1}
outputs:
  sorted:
    type: File
    outputBinding: {glob: reads.bam}
    secondaryFiles: [^.bai]
