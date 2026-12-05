# Compose settings

This file is generated from the field tables in `internal/project`. Do not change it by hand.
Do `make docs` after a change to the tables.

Each setting of a service is in one group (CLAUDE.md rule 5):

- **Supported**: the tool changes it into a runtime option, or does it itself.
- **Ignored**: it has no effect on a local stack.
- **Not supported**: it gives a finding. An error stops `up`. A warning does not. With `--strict`,
  each finding is an error.

## Service settings

| Setting | What the tool does |
|---|---|
| `annotations` | Not supported: warning |
| `attach` | Ignored (no effect on a local stack) |
| `blkio_config` | Not supported: warning |
| `build` | Supported. See the build settings below |
| `cap_add` | Supported |
| `cap_drop` | Supported |
| `cgroup_parent` | Not supported: warning |
| `cgroup` | Not supported: warning |
| `command` | Supported |
| `configs` | Supported. Read-only file mounts. `file:` must be in the project directory |
| `container_name` | Supported. Letters, digits, `_` and `-` only (no `.`) |
| `cpu_count` | Not supported: warning |
| `cpu_percent` | Not supported: warning |
| `cpu_period` | Not supported: warning |
| `cpu_quota` | Not supported: warning |
| `cpu_rt_period` | Not supported: warning |
| `cpu_rt_runtime` | Not supported: warning |
| `cpu_shares` | Not supported: warning |
| `cpus` | Supported. The runtime gives whole CPUs: a fraction is rounded up, with a warning. Also `deploy.resources.limits.cpus` |
| `cpuset` | Not supported: warning |
| `credential_spec` | Not supported: warning |
| `depends_on` | Supported (the tool does it). `service_started`, `service_healthy` and `service_completed_successfully` |
| `deploy` | Supported (the tool does it). Only `resources.limits` (CPUs and memory) |
| `develop` | Ignored (no effect on a local stack) |
| `device_cgroup_rules` | Not supported: error, `up` stops |
| `devices` | Not supported: error, `up` stops |
| `dns_opt` | Supported. Options such as `ndots:2` or `rotate`. Not with `discovery: dns` |
| `dns_search` | Supported. Domain names. Not with `discovery: dns` |
| `dns` | Supported. IP addresses. Not with `discovery: dns`, which gives the resolv.conf itself (NAME_RESOLUTION.md) |
| `dockerfile` | Not supported: error, `up` stops. The Compose schema does not permit it for a service, so the load stops. Use `build.dockerfile` |
| `domainname` | Not supported: warning |
| `entrypoint` | Supported |
| `env_file` | Supported. Each file must be in the project directory |
| `environment` | Supported. The values go to the runtime in an env file, never in argv |
| `expose` | Ignored (no effect on a local stack) |
| `extends` | Supported (the tool does it). `file:` must be in the project directory |
| `external_links` | Not supported: error, `up` stops |
| `extra_hosts` | Supported (the tool does it). Goes into the generated hosts file. `host-gateway` is the Mac |
| `gpus` | Not supported: error, `up` stops |
| `group_add` | Not supported: error, `up` stops |
| `healthcheck` | Supported (the tool does it). Runs with `container exec`. Also from the image |
| `hostname` | Supported. Through the container name (the runtime uses its first label) |
| `image` | Supported |
| `init` | Supported |
| `ipc` | Not supported: error, `up` stops |
| `isolation` | Not supported: warning |
| `label_file` | Supported. Each file must be in the project directory |
| `labels` | Supported. The prefix `dev.container-compose.` is for the tool only |
| `links` | Not supported: error, `up` stops |
| `log_driver` | Not supported: warning |
| `log_opt` | Not supported: warning |
| `logging` | Not supported: warning |
| `mac_address` | Supported. For the first network. A unicast address, unique on each network |
| `mem_limit` | Supported. Less than 200 MiB becomes 200 MiB, with a warning. Also `deploy.resources.limits.memory` |
| `mem_reservation` | Not supported: warning |
| `mem_swappiness` | Not supported: warning |
| `memswap_limit` | Not supported: warning |
| `models` | Not supported: error, `up` stops |
| `name` | Supported. The key of the service in `services`. Letters, digits, `_` and `-` only (no `.`) |
| `net` | Not supported: error, `up` stops |
| `network_mode` | Not supported: error, `up` stops |
| `networks` | Supported (the tool does it). Aliases go into the generated hosts files or the DNS answers. `mac_address` of a network is supported (unicast, unique); `interface_name`, `driver_opts` and fixed addresses are not |
| `oom_kill_disable` | Not supported: warning |
| `oom_score_adj` | Not supported: warning |
| `pid` | Not supported: error, `up` stops |
| `pids_limit` | Not supported: warning |
| `platform` | Supported. `linux/arm64`, or `linux/amd64` through Rosetta. `pull`, the build and the image check use it too |
| `ports` | Supported. The host IP is 127.0.0.1 if the file does not give one. A host port is necessary. The tool combines a range into one value; the runtime permits 64 for each container |
| `post_start` | Not supported: error, `up` stops |
| `pre_start` | Not supported: error, `up` stops |
| `pre_stop` | Not supported: error, `up` stops |
| `privileged` | Not supported: error, `up` stops |
| `profiles` | Supported (the tool does it) |
| `provider` | Not supported: error, `up` stops |
| `pull_policy` | Supported. `missing` or `if_not_present` (the default): pull or build a missing image. `always`: pull at each `up` (not at `start` or `restart`); a new image replaces the container, and `up` stops if the pull fails, also offline. `never`: never pull; `up` stops if the image is not on this Mac, but a service with `build` builds a missing image; `pull` skips the service. `build`: build at each `up`. `always` with `build` acts as `build`, with a warning. An image that a service with `build` makes is local: `always`, `never` and the `pull` command do not pull it or check it before the build. The refresh values (`refresh`, `daily`, `weekly`, `every_<time>`) give a warning and act as `missing` |
| `pull_refresh_after` | Not supported: warning. The interval for `pull_policy: refresh`. The tool does not support the refresh values (see `pull_policy`) |
| `read_only` | Supported |
| `restart` | Supported (the tool does it). Only `no`. Other values give a warning: the runtime has no restart policies |
| `runtime` | Not supported: error, `up` stops |
| `scale` | Supported (the tool does it). Only 1 |
| `secrets` | Supported. Read-only file mounts. `file:` must be in the project directory; `external: true` uses the keychain |
| `security_opt` | Not supported: error, `up` stops |
| `shm_size` | Supported |
| `stdin_open` | Supported. Use it with `tty`. Without `tty`, a warning: the runtime closes the standard input after a detached start |
| `stop_grace_period` | Supported (the tool does it). A label on the container, so `stop` and `down` use it also without the file |
| `stop_signal` | Supported (the tool does it). A label on the container, so `stop` and `down` use it also without the file |
| `storage_opt` | Not supported: warning |
| `sysctls` | Not supported: error, `up` stops |
| `tmpfs` | Supported. No size or mode |
| `tty` | Supported. With `tty: true`, a shell such as `sh` stays running after `up -d`. Use `container-compose exec <service> sh` to use it; there is no `attach` |
| `ulimits` | Supported |
| `umask` | Not supported: warning |
| `use_api_socket` | Not supported: error, `up` stops |
| `user` | Supported |
| `userns_mode` | Not supported: error, `up` stops |
| `uts` | Not supported: error, `up` stops |
| `volume_driver` | Not supported: warning |
| `volumes_from` | Not supported: error, `up` stops |
| `volumes` | Supported. Bind sources must be in the project directory, unless you use `--allow-outside-mounts` |
| `working_dir` | Supported |
| `x-*` | Ignored (no effect on a local stack) |

## Build settings (`build:`)

| Setting | What the tool does |
|---|---|
| `additional_contexts` | Not supported: error, `up` stops |
| `args` | Supported. The values are in the process list while the build runs (SECURITY.md T6) |
| `cache_from` | Not supported: warning |
| `cache_to` | Not supported: warning |
| `context` | Supported. Must be in the project directory, unless you use `--allow-outside-mounts` |
| `dockerfile_inline` | Not supported: error, `up` stops |
| `dockerfile` | Supported |
| `entitlements` | Not supported: error, `up` stops |
| `extra_hosts` | Not supported: error, `up` stops |
| `isolation` | Not supported: warning |
| `labels` | Supported. The same rules as the labels of a service |
| `network` | Not supported: warning |
| `no_cache_filter` | Not supported: warning |
| `no_cache` | Supported |
| `platforms` | Supported. One platform: `linux/arm64`, or `linux/amd64` through Rosetta. It must agree with `platform` of the service. Without it, the build uses `platform` of the service |
| `privileged` | Not supported: error, `up` stops |
| `provenance` | Not supported: warning |
| `pull` | Supported |
| `sbom` | Not supported: warning |
| `secrets` | Supported. Top-level secrets, mounted at `/run/secrets/<id>` during the build. `target` sets the ID. A value from `environment` or the keychain (`external: true`, which Docker Compose does not support for builds) goes into a temporary file (mode 0600) that the tool deletes after the build. `uid`, `gid` and `mode` give a warning |
| `shm_size` | Not supported: warning |
| `ssh` | Supported. Only `default` (your SSH agent), and only with `--allow-ssh-agent`: it gives the build access to your keys |
| `tags` | Supported. More tags for the built image |
| `target` | Supported |
| `ulimits` | Not supported: warning |
| `x-*` | Ignored (no effect on a local stack) |

## Top-level settings

| Setting | What the tool does |
|---|---|
| `name` | Supported. The project name |
| `services` | Supported. See the service settings above |
| `networks` | Supported: `external`, `internal`, `name`. Only the `bridge` driver. `driver_opts`, `ipam` and `enable_ipv4: false` give an error. `labels` and `enable_ipv6` give a warning |
| `volumes` | Supported: `external`, `name`. Only the `local` driver. `driver_opts` gives an error, `labels` a warning |
| `secrets`, `configs` | Supported. See `secrets` and `configs` above |
| `include` | Supported. The files must be in the project directory |
| `models`, `jobs` | Not supported: error, `up` stops |
| `x-container-compose` | The settings of this tool: `discovery` (`hosts` or `dns`, docs/NAME_RESOLUTION.md) and `strict` (`true` or `false`). Another key gives an error |
| `x-*` (other) | Ignored. The `x-*` rows above are extensions in a service or a build |
