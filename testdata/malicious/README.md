# Dangerous Compose files

Each directory is a project that the tool must refuse before it calls the runtime (SECURITY.md §9).
`internal/cli/malicious_test.go` copies each directory, runs `up -d` with the fake runtime, and requires
an error and zero runtime calls.

The test also makes the cases that git cannot store well: symlinks, a very large file, and a state
directory that is a symlink.

To add a case, add a directory with a `compose.yaml` and the other files that the case needs.
