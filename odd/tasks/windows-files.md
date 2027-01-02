# State files on Windows

CI failed twice on Windows after the change for silent agents, each time in code from before it:

- `TestAttemptPatchWithoutHardLinks`: a patch was read while another goroutine was saving it.
- `TestWindows`: `step run --detach` read the file that announces the start while the detached process was renaming it, and answered with an internal error. This can happen to a user.

**Cause.** Haro saves small files by writing a temporary one and renaming it. On Windows a file cannot be opened while it is being renamed, nor replaced while somebody reads it.

**Change.** `internal/statefile` reads and renames, and on Windows insists for up to two seconds when another process is using the file. The engine and the start of detached steps use it. Other systems behave as before. Errors of any other kind are returned at once, except a lack of permission when replacing a file on Windows, which looks the same as a file in use.

**Evidence.** A test reads one file from four goroutines while it is replaced 300 times. It can only fail on Windows, so CI is what confirms it. Its first version read without a pause, which left no moment to replace the file and failed once in `main`; the readers now pause for 2 ms, still far more often than Haro reads.
