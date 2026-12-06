# Release procedure

This document tells how to make a release and how to rebuild a release binary yourself.

## Facts

- A release is a Git tag `vX.Y.Z` and a GitHub Release with these files:

  | File | Made by | Signature | Hash in |
  |---|---|---|---|
  | `container-compose` | CI | None. The output of `make build` | `SHA256SUMS` |
  | `container-compose-unsigned.pkg` | CI | None | `SHA256SUMS` |
  | `container-compose-signed` | The maintainer's Mac | Developer ID Application, notarized | `SHA256SUMS-signed` |
  | `container-compose-signed.pkg` | The maintainer's Mac | Developer ID Installer, notarized, stapled | `SHA256SUMS-signed` |

- The two packages install `/usr/local/bin/container-compose` and register the plugin in
  `/usr/local/libexec/container-plugins/compose` (DESIGN.md D24). They have no install scripts.
- The build is reproducible. The same commit gives the same binary, also in a different directory or
  on a different Mac. `make build` uses `-trimpath`, `CGO_ENABLED=0` and the exact Go version of
  `go.mod` (`GOTOOLCHAIN`; Go downloads that version if necessary). A package has timestamps, so its
  hash is different for each build. The binary in it is the same.
- **Signing is always a manual step on the maintainer's Mac.** The private keys and the notary
  credentials never go to GitHub or to CI (SECURITY.md §7). Signing only adds files. It never changes
  `container-compose`, `container-compose-unsigned.pkg` or `SHA256SUMS`.
- The Homebrew formula installs `container-compose-signed`.
- `v0.2.1` and earlier releases have only `container-compose` and `SHA256SUMS`, without a signature.

## Make a release

When you push a tag `vX.Y.Z`, CI runs all checks, builds the binary and the unsigned package on
macOS, writes the release notes, and makes a **draft** release with the three unsigned files. Only the
`release` job can write to the repository, and only for a tag. You sign the draft on your Mac, then you
publish it.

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
3. Update the status in `ROADMAP.md` and `README.md`. Optional: write a short summary in
   `docs/releases/vX.Y.Z.md` (see "Release notes"), and commit it. Look at the notes before the tag:

   ```bash
   make release-notes TAG=vX.Y.Z
   ```

   Commit and push.
4. Make an annotated tag, and push it. This starts the release run:

   ```bash
   git tag -a vX.Y.Z -m "container-compose vX.Y.Z"
   ```

   ```bash
   git push origin vX.Y.Z
   ```

5. When the run is complete, sign the draft on the Mac with the Developer ID keys (see "Sign a
   release"). The command first builds the tag itself and compares the hashes. It stops if a hash is
   different:

   ```bash
   make sign-release TAG=vX.Y.Z
   ```

6. Read the notes of the draft on GitHub. Change them there if necessary. Then publish it:

   ```bash
   gh release edit vX.Y.Z --draft=false
   ```

7. Update the formula in the tap repository `danieldonoghue/homebrew-tap`. The README of the tap gives
   the steps. The formula uses `container-compose-signed`, and the hash comes from
   `SHA256SUMS-signed`.

### Recovery

- **The CI run fails, or the code of the tag is wrong:** delete the draft and the tag, repair the
  cause, and start again with a new tag. The ruleset "release tags" prevents the deletion of a `v*` tag.
  Set the ruleset to "Disabled" for the deletion, then set it to "Active" again.
- **`make sign-release` stops before the upload:** nothing changed in the draft. Repair the cause (for
  example the network or a setting), and run the command again.
- **The upload stops after one or two files:** the script keeps the signed files and tells their
  directory. Delete the signed files that are in the draft (`gh release delete-asset vX.Y.Z
  container-compose-signed`, and the same for the other two names). Then run `make sign-release` again.
  It signs and notarizes again; the kept files are only for an examination.
- **The check after the upload stops** ("changed in the release", "changed during the upload", "not the
  uploaded file" or "not exactly the six expected files"): **do not publish.** Something other than the
  script changed the release. Find the cause first. Then delete the draft and the tag, and start again.
- **Apple does not accept a file:** the error gives the `notarytool log` command with the submission
  ID. The log tells the cause.
- **Two drafts with the same tag:** the script stops. Delete the extra draft on GitHub, and run it again.

## Release notes

`scripts/release-notes.sh` writes the notes. CI uses them for the draft. They contain:

- The summary in `docs/releases/vX.Y.Z.md`, if the file exists. Otherwise one line with the version.
- The summary comes from the commit of the tag (or `HEAD` before the tag), not from the working tree.
  It must be a regular file, not a symbolic link.
- The `Changelog:` trailers of the commits since the previous `vX.Y.Z` tag, in groups (see below). A
  pre-release tag such as `v1.0.0-rc1` is not a previous tag.
- A folded list "All commits" with the subject of each commit, newest first. Commits
  `Release vX.Y.Z…` are not included. If no commit has a trailer, the notes show this list unfolded.
- The fixed text of the template `scripts/release-notes.md`: installation, files, checks and the tested
  runtime. Update the line "Tested with" when the tested `container` or macOS version changes.

Commit subjects and trailer texts are plain text. The script escapes Markdown and HTML characters, and
puts each `@name` into a code span, so GitHub notifies nobody. It shows a warning for a web address in
a subject or a trailer, and for a `Changelog:` line that is not a trailer. Read each warning before you
publish.

Write all notes in ASD-STE100 Simplified Technical English.

### Changelog trailers

Each commit with a change that a user can see gets one or more `Changelog:` trailers. A trailer is a
line in the last paragraph of the commit message, next to `Co-Authored-By:`:

```
hosts: refresh the file of a dependent after a restart

Changelog: fix - A restarted service gets its new address in the hosts files of its dependents.
```

| Category | Section in the notes |
|---|---|
| `security` | Security fixes |
| `new` | New |
| `fix` | Fixes |
| `behaviour` | Changes in behaviour |

Put ` - ` (a space, a hyphen and a space) between the category and the text. Write the text for
users, not for developers. A commit without a trailer (for example a test or a change to RELEASE.md) is
only in the folded list. A trailer with another category or another separator goes to "Other
changes", and the script shows a warning. The trailers start after `v0.2.1`.

The notes compare with the previous release, not with the previous commit. A change to a feature that
is new in the same release gets no `fix` line. Before you publish, read the draft notes, and remove
or correct each line that does not make sense for users of the previous release (step 6).

The trailers must be in the **last paragraph** of the message, with no empty line between them and
`Co-Authored-By:` or other trailers. Git does not read a `Changelog:` line in another paragraph as a
trailer, so the line is not in the notes.

The notes use only the final commit message on `master`. With a pull request, the squash setting of
the repository (Settings > General > Pull Requests, "Default commit message") decides that message:

| Setting | The trailers come from |
|---|---|
| "Default message" (the current setting) | The messages of the commits in the pull request |
| "Pull request title and description" | The description of the pull request. Trailers in the commits are lost |
| "Pull request title" | Nowhere. All trailers are lost |

In the merge dialog, you can change the message before you confirm. Before each squash merge, make
sure that the message has the correct `Changelog:` lines.

## Sign a release

`scripts/sign-release.sh` (`make sign-release TAG=vX.Y.Z`) does these steps on the maintainer's Mac:

1. It stops if the release is published, if more than one release has the tag, or if the release does
   not have exactly the three files of CI. It never replaces a file.
2. It builds the tag from a fresh clone, and downloads the three files of CI. It stops if the hash of
   the local binary, of the release binary and of the line in `SHA256SUMS` are not the same. It checks
   `container-compose-unsigned.pkg` with `scripts/build-pkg.sh --verify` of the tag: the files, their
   modes and owners, the install location, no scripts, and the two binaries and the manifest.
3. It signs a copy of the binary with the Developer ID Application certificate (`codesign`, hardened
   runtime, secure timestamp), verifies the signature, and makes sure that the team is `TEAM_ID`.
4. It makes `container-compose-signed.pkg` from the signed binary, with the `scripts/build-pkg.sh` of
   the tag, and signs it with the Developer ID Installer certificate of `TEAM_ID`.
5. It sends a zip of the binary and the package to Apple's notary service (`notarytool`), and waits
   for `Accepted`. It staples the ticket to the package.
6. It writes `SHA256SUMS-signed`, and uploads the three signed files to the draft. Then it makes sure
   that it is the same release, that the release has exactly six files, and that the unsigned files did
   not change. It does not publish.

`SIGN_DRY_RUN=1 make sign-release TAG=vX.Y.Z` does only steps 1 and 2. It also operates on a published
release.

### One-time setup on the signing Mac

You need two certificates from the Apple developer account. Only the Account Holder can make them.
Each certificate has a private key in your login keychain. The key never leaves the Mac.

| Certificate | Signs |
|---|---|
| Developer ID Application | The binary |
| Developer ID Installer | The package |

To make a certificate without Xcode:

1. Open **Keychain Access**. Select **Keychain Access > Certificate Assistant > Request a Certificate
   From a Certificate Authority**.
2. Type your email address and your name. Keep "CA Email Address" empty. Select **Saved to disk**, and
   click **Continue**. Keychain Access makes the private key in the login keychain, and saves a
   `.certSigningRequest` file.
3. Go to `https://developer.apple.com/account/resources/certificates/add`. Select the certificate type
   (**Developer ID Installer** or **Developer ID Application**), and click **Continue**.
4. Select the profile type **G2 Sub-CA**. Upload the `.certSigningRequest` file, and click
   **Continue**.
5. Download the `.cer` file, and double-click it. Keychain Access adds it to the login keychain.
6. Make sure that the identity is complete. This command must show the certificate:

   ```bash
   security find-identity -v
   ```

   If it does not, the private key is not in the keychain. In Keychain Access, open **My
   Certificates**. The certificate must have a key below it. If it has no key, make a new request on
   this Mac (step 1).

Then store the notary credentials in the keychain. Use an app-specific password or an App Store Connect
API key. The command asks for the secret; it does not go into a file:

```bash
xcrun notarytool store-credentials container-compose-notary --apple-id <apple-id> --team-id <team-id>
```

Give the four settings in the environment, or in `release.env` in the repository directory. Git
ignores that file. The script reads only these four lines, as data. The names must be the full names
from the output of `security find-identity -v`, and each must end with the team ID in parentheses:

```bash
SIGN_IDENTITY=Developer ID Application: <name> (<team-id>)
INSTALLER_IDENTITY=Developer ID Installer: <name> (<team-id>)
NOTARY_PROFILE=container-compose-notary
TEAM_ID=<team-id>
```

`TEAM_ID` is the 10-character team ID of your developer account. The script stops if a signature has
another team.

A bare binary cannot get a stapled notarization ticket. macOS checks the ticket online when the binary
starts the first time. The package has a stapled ticket, so its check also operates offline.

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

The hash must be the same as the line `container-compose` in `SHA256SUMS`.

To check the signature of a downloaded signed binary:

```bash
codesign --verify --strict --verbose=2 container-compose-signed
```

```bash
codesign --display --verbose=2 container-compose-signed
```

The `Authority` lines must start with `Developer ID Application`, and `TeamIdentifier` must be the
team of the maintainer.

To check the signed package:

```bash
pkgutil --check-signature container-compose-signed.pkg
```

```bash
spctl --assess --type install --verbose=2 container-compose-signed.pkg
```

The first line of the certificate chain must start with `Developer ID Installer`. `spctl` must say
`accepted` and `source=Notarized Developer ID`.
