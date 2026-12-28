For each defect of the review reports, check only whether it is solved or was discarded with a good reason. The reasons are in correction.md. Then run `go build ./...`, `go vet ./...` and `go test ./...`: no other step runs them after the correction.

Leave a verdict per defect in check.md. Report fail if any is not solved or a command fails.
