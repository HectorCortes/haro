# Pending

Small changes agreed for a coming version. Remove an entry in the change that makes it.

## Details

- Haro was not tried on Windows beyond its unit tests in CI. The end-to-end tests of parallel parts ran once on Linux with `core.autocrlf=true` and showed no defect.
- Edits made between the death of an agent's process and the next command of Haro are taken as the agent's: they cannot be told apart.
- Authors of a solution follow the path of a file. If the branch renames a file of an earlier solution and another file conflicts again, the renamed file loses its author in the commit and the report. No work is lost.

## To design

- **Wake the orchestrator less.** One command that moves an execution forward by itself and returns only for something to approve, a failure or the end. Today each step that ends wakes the orchestrator, which reads its whole context again. In this project those notices, with the ones of CI, were an estimated 94 of the 259 USD at list price of the orchestrator (Opus 5.6 in Claude Code, 24 December to 2 January); the estimated saving is 35 to 45 USD.
- **Shorter answers.** A brief summary first, with the path to the full report. A fifth of the answers were 65% of the text that the orchestrator read. Estimated saving: about 14 USD in the same period.
