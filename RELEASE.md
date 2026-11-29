# Release procedure

This document tells how to make a release and how to rebuild a release binary yourself.

## Facts

- A release is a Git tag `vX.Y.Z` and a GitHub Release with two files: `container-compose`
  (darwin/arm64) and `SHA256SUMS`.
- The build is reproducible. The same commit gives the same binary, also in a different directory or
  on a different Mac. `make build` uses `-trimpath`, `CGO_ENABLED=0` and the exact Go version of
  `go.mod` (`GOTOOLCHAIN`; Go downloads that version if necessary).
- The binary does not have a Developer ID signature, and Apple did not notarize it. Thus the
  recommended installation is from source (README). Signing and notarization come when the repository
  is public (ROADMAP.md).

## Make a release

Do the steps in this sequence. Each push needs the consent of the maintainer.

1. Make sure that `master` is clean and pushed, and that CI passes for its last commit.
2. Do the local checks. All must pass:

   ```bash
   make check lint vuln
   ```

   ```bash
   make integration
   ```

   ```bash
   make fuzz FUZZTIME=1m
   ```

   After `make integration`, make sure that no `ccprobe-` resources stay (`container list --all`).
3. Update the status in `ROADMAP.md` and `README.md`. Commit and push.
4. Make an annotated tag, and push it:

   ```bash
   git tag -a vX.Y.Z -m "container-compose vX.Y.Z"
   ```

   ```bash
   git push origin vX.Y.Z
   ```

5. Build the release files from the tag on a clean tree:

   ```bash
   make clean checksums
   ```

6. Wait for the CI run of the tag. Download its `container-compose-darwin-arm64` artifact, and compare
   its `SHA256SUMS` with `dist/SHA256SUMS`. They must be the same. If they are different, stop and
   find the cause.

   ```bash
   gh run download --name container-compose-darwin-arm64 --dir /tmp/cc-ci
   ```

   ```bash
   diff /tmp/cc-ci/SHA256SUMS dist/SHA256SUMS
   ```

7. Make the GitHub Release. Write the notes in ASD-STE100 Simplified Technical English. Tell the
   changes, the tested runtime version and the known limits.

   ```bash
   gh release create vX.Y.Z dist/container-compose dist/SHA256SUMS --title "vX.Y.Z" --notes-file notes.md
   ```

8. Download the files of the release into an empty directory, and examine the checksum:

   ```bash
   shasum -a 256 -c SHA256SUMS
   ```

## Rebuild a release yourself

You can make sure that a release binary comes from its tag:

```bash
git clone https://github.com/danieldonoghue/container-compose.git
```

```bash
cd container-compose && git checkout vX.Y.Z
```

```bash
make build && shasum -a 256 dist/container-compose
```

The hash must be the same as the line in the `SHA256SUMS` of the release.
