# Pending

Small changes agreed for a coming version. Remove an entry in the change that makes it.

## Details

- Haro was not tried on Windows beyond its unit tests in CI. The end-to-end tests of parallel parts ran once on Linux with `core.autocrlf=true` and showed no defect.
- Edits made between the death of an agent's process and the next command of Haro are taken as the agent's: they cannot be told apart.
- Authors of a solution follow the path of a file. If the branch renames a file of an earlier solution and another file conflicts again, the renamed file loses its author in the commit and the report. No work is lost.
