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

CI makes the release files. When you push a tag `vX.Y.Z`, CI runs all checks, builds the binary on
macOS, and makes a **draft** release with `container-compose` and `SHA256SUMS`. Only the `release` job
can write to the repository, and only for a tag. You publish the draft.

Do the steps in this sequence. Each push needs the consent of the maintainer.

1. Make sure that `master` is clean and pushed, and that CI passes for its last commit.
2. Do the checks that CI cannot do. All must pass:

   ```bash
   make integration
   ```

   ```bash
   make fuzz FUZZTIME=1m
   ```

   After `make integration`, make sure that no `ccprobe-` resources stay (`container list --all`).
3. Update the status in `ROADMAP.md` and `README.md`. Commit and push.
4. Make an annotated tag, and push it. This starts the release run:

   ```bash
   git tag -a vX.Y.Z -m "container-compose vX.Y.Z"
   ```

   ```bash
   git push origin vX.Y.Z
   ```

5. Optional, but recommended: make sure that the CI binary is the binary of the tag. Build it yourself
   on a clean tree, and compare the hash with the `SHA256SUMS` in the summary of the `build` job of the
   run (or in the draft). They must be the same. If they are different, do not publish, and find the
   cause.

   ```bash
   make clean build && shasum -a 256 dist/container-compose
   ```

6. Open the draft release. Write the notes in ASD-STE100 Simplified Technical English: the changes,
   the tested runtime version and the known limits. Then publish it:

   ```bash
   gh release edit vX.Y.Z --notes-file notes.md --draft=false
   ```

If a step fails after the tag push, delete the draft and the tag, repair the cause, and start again
with a new tag.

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
