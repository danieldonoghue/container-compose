# Troubleshooting

Find your problem below. For the facts about the runtime, refer to
[APPLE_CONTAINER.md](../APPLE_CONTAINER.md). Use `--debug` to see each call of the `container` CLI
(secret values are hidden).

## `up` stops at `network create`, or after 5 minutes

**Cause:** the macOS daemon `InternetSharing` does not answer. The vmnet helper of the runtime needs it
to make a network. Your Wi-Fi and internet can still operate.

A known trigger: a container on two networks was restarted, got traffic, and then stopped after the
other containers on its networks had stopped (APPLE_CONTAINER.md §4). `down` and `stop` of this tool
stop all containers at the same time to avoid this. Manual `container stop` and `container delete`
commands, and a `down` of another project on a shared external network, can still cause it.

**Repair:**

1. Stop the daemon. launchd starts it again when it is necessary:

   ```bash
   sudo killall -9 InternetSharing
   ```

2. Restart the runtime:

   ```bash
   container system stop
   ```

   ```bash
   container system start
   ```

Do not use `launchctl kickstart` for this daemon. System Integrity Protection refuses it.

## `XPC connection error: Connection interrupted`, then all containers stop

**Cause:** the API server of the runtime (`container-apiserver`) stopped with a fault. This occurred
once while `up` showed the logs (APPLE_CONTAINER.md §2). launchd starts the API server again, but the
containers stopped with it. The tool cannot prevent this.

**Repair:**

1. If `up` then fails with `container expected to be in created state, got: running`, the runtime has a
   wrong state for a container. Remove the containers:

   ```bash
   container compose down
   ```

2. Start them again:

   ```bash
   container compose up -d
   ```

macOS keeps a crash report in `~/Library/Logs/DiagnosticReports/container-apiserver-*.ips`. Apple can
use it.

## PostgreSQL: `directory ... exists but is not empty`

**Cause:** the root of a runtime volume contains `lost+found`, because the volume is an ext4 image.

**Repair:** use a subdirectory of the volume for the data:

```yaml
services:
  db:
    image: postgres:17
    environment:
      PGDATA: /var/lib/postgresql/data/pgdata
    volumes: [db:/var/lib/postgresql/data]
volumes:
  db: {}
```

## A pull from a private registry fails

Example: `refusing insecure credential exchange: authorization server https://ghcr.io/token issued its
own authentication challenge`.

**Cause:** the runtime has no login for the registry. It does not use the credentials of
`docker login`. Without a login, the registry refuses the anonymous token request for a private
image, and the runtime gives this message.

**Repair:** log in one time with the command of the runtime. container-compose then uses the login for
each pull. For GitHub (`ghcr.io`), use a token with the `read:packages` scope. If your organization
uses SAML SSO, authorize the token for the organization.

```bash
container registry login ghcr.io --username YOUR_GITHUB_USER --password-stdin
```

Type the token, then push Enter and Ctrl-D. With the GitHub CLI, you can give its token. First add the
scope with `gh auth refresh -s read:packages`:

```bash
gh auth token | container registry login ghcr.io --username YOUR_GITHUB_USER --password-stdin
```

`container registry list` shows the logins.

## `cannot exceed more than 64 port publish descriptors`

The runtime permits 64 published ports or port ranges for each container. container-compose combines
a range such as `10000-10099:10000-10099` into one value. If a service still has more than 64, `up`
stops with a finding. **Repair:** use ranges for ports that follow each other, or publish fewer ports.

## A container cannot connect to a service on my Mac

The tool adds `host.docker.internal` to each hosts file. It is the gateway address of the network of
the container. A service on the Mac that listens only on 127.0.0.1 is not reachable from a container.

**Repair:** make the service on the Mac listen on all addresses (`0.0.0.0`), or on the gateway address.
`container network list` shows the gateway.

## A service cannot resolve the name of another service

A container resolves only the services in its `depends_on` (also their dependencies) and their
aliases.

**Repair:** add the service to `depends_on`. If `ps` shows `running (stale hosts)`, a dependency got a
new address. Do `up` again, or restart the service.

In the `dns` mode (`x-container-compose: {discovery: dns}`, [NAME_RESOLUTION.md](NAME_RESOLUTION.md)),
each service resolves each running service on its networks. If a name does not resolve:

1. Make sure that `ps` shows the container `<project>-dns` with the service `(dns)` as `running`.
2. Make sure that the two services have a network in common.
3. If you started a container with `container start`, do `up` again. Only `up`, `start` and `restart`
   update the names.

## `bind source ... is outside the project directory`

The tool refuses host paths outside the project directory, because a cloned Compose file must not read
your files.

**Repair:** if you trust the file, use `--allow-outside-mounts`. For a sensitive path, for example
`~/.ssh`, the tool needs `--allow-sensitive-mounts`.

## `container compose` is not found

**Repair:** register the plugin one time. It needs an administrator, so `sudo` can ask for your
password:

```bash
sudo "$(command -v container-compose)" plugin install
```

In a source directory, `make install-plugin` does the same. If the plugin shows a warning about the
owner or the mode of its files, install it again with the same command. Root must own the plugin
files.

## `container compose` runs an old version

`brew upgrade` and `make install` do not change the plugin. `container-compose version` tells when the
registered plugin is a different binary.

**Repair:** register the plugin again:

```bash
sudo "$(command -v container-compose)" plugin install
```

## A DNS setting stays after I removed it

The runtime keeps the values of `~/.config/container/config.toml` after you delete the file.

**Repair:** write the value again with an empty value (for example an empty `[dns]` section). Then do
`container system stop` and `container system start`.

## An external secret is not found

**Cause:** external secrets are in the login keychain. Their name includes the canonical project
directory (after symlinks). A project in another directory has other secrets.

**Repair:** in the project directory, do:

```bash
container-compose secret set NAME
```
