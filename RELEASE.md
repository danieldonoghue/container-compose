# Release procedure

This document tells how to make a release and how to rebuild a release binary yourself.

## Facts

- A release is a Git tag `vX.Y.Z` and a GitHub Release with these files: `container-compose`
  (darwin/arm64), `SHA256SUMS`, and for a signed release `SHA256SUMS-unsigned`.
- The build is reproducible. The same commit gives the same binary, also in a different directory or
  on a different Mac. `make build` uses `-trimpath`, `CGO_ENABLED=0` and the exact Go version of
  `go.mod` (`GOTOOLCHAIN`; Go downloads that version if necessary).
- **Signing.** The maintainer signs and notarizes the binary on their own Mac, after CI made the
  draft. The private key and the notary credentials never go to GitHub or to CI. A signature changes
  the binary, so a signed release has two hashes: `SHA256SUMS` (the signed file that you download) and
  `SHA256SUMS-unsigned` (the file that `make build` gives). `v0.2.0` and earlier releases are not signed.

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

6. On the Mac with the Developer ID key, sign and notarize the binary of the draft (see "Sign a
   release" below). The command does step 5 again first, and stops if a hash is different:

   ```bash
   make sign-release TAG=vX.Y.Z
   ```

7. Open the draft release. Write the notes in ASD-STE100 Simplified Technical English: the changes,
   the tested runtime version and the known limits. Then publish it:

   ```bash
   gh release edit vX.Y.Z --notes-file notes.md --draft=false
   ```

8. Update the formula in the tap repository `danieldonoghue/homebrew-tap` (`url`, `sha256` and
   `TAG_COMMIT`). The README of the tap gives the steps.

If a step fails after the tag push, delete the draft and the tag, repair the cause, and start again
with a new tag. The ruleset "release tags" prevents the deletion of a `v*` tag. Set the ruleset to
"Disabled" for the deletion, then set it to "Active" again.

## Sign a release

`scripts/sign-release.sh` (`make sign-release TAG=vX.Y.Z`) does these steps on the maintainer's Mac:

1. It builds the tag from a fresh clone, downloads the draft binary and `SHA256SUMS`, and stops if
   the three hashes are not the same.
2. It signs the binary with the Developer ID (`codesign`, hardened runtime, secure timestamp), and
   verifies the signature.
3. It sends a zip of the binary to Apple's notary service (`notarytool`), and waits for `Accepted`.
4. It uploads the signed binary, a new `SHA256SUMS` and `SHA256SUMS-unsigned` to the draft. It does
   not publish.

`SIGN_DRY_RUN=1 make sign-release TAG=vX.Y.Z` does only step 1. It also operates on a published
release.

### One-time setup on the signing Mac

1. Make sure that the keychain has the certificate **Developer ID Application** with its private key
   (Keychain Access, My Certificates). Only the Account Holder of the developer account can make one.
2. Store the notary credentials in the keychain. Use an app-specific password or an App Store Connect
   API key. The command asks for the secret; it does not go into a file:

   ```bash
   xcrun notarytool store-credentials container-compose-notary --apple-id <apple-id> --team-id <team-id>
   ```

3. Give the two settings in the environment, or in `release.env` in the repository directory. Git
   ignores that file. The script reads only these two lines, as data:

   ```bash
   SIGN_IDENTITY=Developer ID Application: <name> (<team-id>)
   NOTARY_PROFILE=container-compose-notary
   ```

A bare binary cannot get a stapled notarization ticket. macOS checks the ticket online when the
binary starts the first time.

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

The hash must be the same as the line in `SHA256SUMS-unsigned` (a signed release) or `SHA256SUMS`
(an earlier release).

To check the signature of a downloaded binary of a signed release:

```bash
codesign --verify --strict --verbose=2 container-compose
```

```bash
codesign --display --verbose=2 container-compose
```

The `Authority` lines must start with `Developer ID Application`, and `TeamIdentifier` must be the
team of the maintainer.
