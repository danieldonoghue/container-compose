# Contributing

Thank you for your help. This document tells how to make a change. Read it before you open a pull
request.

## Before you start

- Read [SECURITY.md](SECURITY.md) before you change input processing, files, processes, ports, mounts
  or installation. Security is more important than functions.
- Read [DESIGN.md](DESIGN.md) before you add a package, a dependency or a command. A new dependency
  needs a reason in DESIGN.md and an exact version.
- The tool is for local development on the Apple `container` runtime. Do not say that it is compatible
  with Docker Compose.
- Report a security problem privately (SECURITY.md §8). Do not open a public issue for it.

## Checks

Each of these must pass before a commit:

```bash
make check   # gofmt, go vet, unit tests, fuzz seeds and the tests of the release scripts
```

```bash
make lint    # staticcheck, after a change to Go code
```

Unit tests must not need the runtime. Use `internal/runtime/fake`. After a change to
`internal/runtime` or to the orchestrator, also do `make integration`. It needs `container system
start`.

## Writing

Write documents, help text, error messages and commit messages in ASD-STE100 Simplified Technical
English: short sentences, the active voice, one instruction in each sentence, and one word for one
meaning.

## Commits

- Each commit contains one discrete change. Do not put unrelated changes in one commit.
- The subject has the form `<area>: <what changed>`, for example `hosts: refresh the file of a
  dependent after a restart`.
- Use an email address that can be public. GitHub gives you a `noreply` address for this.

### Changelog trailer

The release notes come from the commit messages. If users can see the change, add a `Changelog:`
line to the last paragraph of the commit message:

```
hosts: refresh the file of a dependent after a restart

<the body of the message>

Changelog: fix - A restarted service gets its new address in the hosts files of its dependents.
```

| Category | Use it for |
|---|---|
| `security` | A security fix |
| `new` | A new command, option or supported setting |
| `fix` | A bug fix |
| `behaviour` | A change that can make an existing project or command operate differently |

- Put ` - ` (a space, a hyphen and a space) between the category and the text.
- Write the text for users. Tell what changed for them, not how the code changed.
- One commit can have more than one `Changelog:` line.
- A change that users cannot see (for example a test, CI or a development document) gets no line.
- Compare with the last release, not with the last commit. A change to a feature that is not released
  yet gets no `fix` line: for users, the feature is new. If the change makes the `new` or `behaviour`
  line of that feature wrong, the maintainer corrects that line in the draft notes.

With a pull request, put the `Changelog:` lines in your commits. The release notes use only the final
commit message on `master`. GitHub makes that message from the merge settings of the repository, and
the maintainer can change it before the merge. Thus the maintainer makes sure that the lines are in
it. RELEASE.md, "Changelog trailers", has the full rules.
