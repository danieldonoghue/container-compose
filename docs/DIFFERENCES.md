# Differences from Docker Compose

`container-compose` reads the Compose file format, but it is not Docker Compose and it is not
compatible with it. The runtime is different, and the tool is for local development only. This
document tells the differences that you will see. [SETTINGS.md](SETTINGS.md) tells what the tool does
with each setting.

## The runtime

| Topic | Docker Compose | container-compose |
|---|---|---|
| Container | A process on a shared Linux kernel | A small VM for each container. The start takes longer, and each container uses more memory |
| Address of a container | Usually the same after a restart | A new address at each start |
| Name resolution | DNS for services on each network | Generated hosts files (default). A container resolves only its `depends_on` services (also their dependencies) and their aliases. With `x-container-compose: {discovery: dns}`, a CoreDNS container for each project resolves each service on the networks of the container ([NAME_RESOLUTION.md](NAME_RESOLUTION.md)) |
| Restart policies | `restart:` operates | Not available (no daemon). A value other than `no` gives a warning |
| Health checks | The engine runs them | The tool runs them with `container exec` during `up`. It reads a check from the image too |
| Logs | Interleaved, with timestamps | No timestamps. Lines that a program writes to stdout and stderr at the same time can come in the wrong sequence (the runtime reads the two streams separately) |
| CPU and memory | Fractions of a CPU, any memory | Whole CPUs, 200 MiB or more. The runtime adds one CPU and some memory for itself |
| Platform | Many platforms | `linux/arm64`, or `linux/amd64` through Rosetta. A build makes an image for one platform only |
| `pull_policy: always` with `build` | Pulls the image, and builds it only if the pull fails | Builds the image at each `up`, with a warning |
| `tty: true` with `docker attach` | `attach` connects to the shell | There is no `attach`. Use `container-compose exec <service> sh` |
| `pull_policy: daily`, `weekly`, `every_<time>`, `refresh` | Pull again after the time | A warning. The tool pulls only a missing image. Use `always` or `container-compose pull` |
| `stdin_open` without `tty` | Keeps the standard input open | The runtime closes the standard input after a detached start. A warning tells you. Use `tty: true` to keep a shell such as `sh` running |
| `dns`, `dns_search`, `dns_opt` | Used with the embedded DNS | Passed to the runtime in hosts mode. With `discovery: dns`, they give an error |
| Stop sequence | Dependents first | `stop`, `down` and Ctrl-C stop the containers at the same time, because of a runtime bug (TROUBLESHOOTING.md, "`up` stops at `network create`") |

## Security defaults

| Topic | Docker Compose | container-compose |
|---|---|---|
| Published ports | All addresses (`0.0.0.0`) | `127.0.0.1`, if the file does not give a host IP |
| Bind mounts outside the project | Permitted | Refused, unless you use `--allow-outside-mounts` |
| Bind mounts of sensitive paths (`~`, `~/.ssh`, `/`, `/var/run` and others) | Permitted | Refused, unless you use `--allow-sensitive-mounts` |
| `env_file`, `label_file`, `secrets` and `configs` files outside the project | Permitted | Refused |
| `include` and `extends` outside the project | Permitted | Refused. These settings cannot use interpolation. Include keys must be lowercase |
| Relative `env_file` or `project_directory` in an included file, relative paths in an extended file | Permitted | Refused: the result depends on the current directory. Put these settings in the first Compose file |
| A Compose file with more than one YAML document (`---`) | Permitted | Refused |
| `COMPOSE_FILE` in a `.env` file | Any file | Only files in the directory of the `.env` file |
| An `external` volume or network of another project | Permitted | Refused if this tool made it for another project, unless you use `--allow-shared-resources` |
| `build.ssh: [default]` (your SSH agent in a build) | Permitted | Refused, unless you use `--allow-ssh-agent`. Only `default` |
| `privileged`, `network_mode`, `devices`, `pid`, `ipc` and others | Permitted | Error |
| Environment values | In the API request | In an env file with mode 0600 that the tool deletes after `create`. Never in argv |
| Build secrets | The value can come from an environment variable of the build process. No `external` secrets in a build | The value goes to the build only as a file: a temporary file with mode 0600 that the tool deletes after the build. Never in argv or in the environment of `container`. `external: true` takes the value from the keychain |
| External secrets | Swarm only | The macOS login keychain (`container-compose secret set NAME`) |

## Names and ownership

- A service name cannot contain `.`. A `container_name` must have letters, digits, `_` and `-` only.
- The tool owns a resource only if its name, its project label and its project ID label agree. The
  project ID comes from the project directory. Thus a Compose file in another directory with the same
  project name does not change your resources.
- `down -v` never deletes external volumes. A rollback after a failed `up` never deletes volumes.

## Commands

- Global options (`-f`, `-p`, `--profile` and others) go before the command:
  `container-compose -f dev.yaml up -d`.
- Hosts mode: `up` makes a dependent container again when a dependency got a new address, and `ps`
  shows `running (stale hosts)` when a dependency got a new address after the last `up`. The `dns`
  mode does not need this.
- `config` hides environment and build argument values, unless you use `--show-secrets`.
- `scale`, `watch`, `cp`, `top`, `events`, `pause` and `run` are not available.
