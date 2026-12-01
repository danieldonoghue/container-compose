# Name resolution between services

The `container` runtime does not resolve the names of other containers. `container-compose` supplies this
function in one of two modes:

- **`hosts`** (the default): each container gets a generated `/etc/hosts` file.
- **`dns`** (optional): a small DNS server for the project, in its own container.

DESIGN.md §8 tells how the two modes operate inside.

## Compare the modes

| Topic | `hosts` (default) | `dns` |
|---|---|---|
| Names that a service can resolve | Only the services in its `depends_on` (also their dependencies) | Each running service on its networks |
| A service gets a new address (restart) | `up` makes its dependents again | The names change in about 1 s. No container is made again |
| Extra cost | None | One more VM with 256 MiB (a test with 200 MiB used about 200 MB on the Mac). `up` waits about 1 s after each service start that changes the names |
| Image | None | `docker.io/coredns/coredns:1.15.0`, pinned by its digest. `up` pulls it one time |
| Names of external hosts (for example `github.com`) | The DNS of the runtime | Forwarded to the DNS of the runtime |

Use `hosts` mode for most projects. Use `dns` mode if:

- a service must find services that are not in its `depends_on`;
- services restart frequently, and you do not want their dependents to be made again;
- a program reads its server names from a configuration and not from `depends_on`.

## Turn on `dns` mode

Add this top-level setting to the Compose file:

```yaml
x-container-compose:
  discovery: dns
```

Then do `up` again:

```bash
container compose up -d
```

`up` makes the containers again one time, because each container now mounts another `/etc/resolv.conf`.
Then `ps` shows one more container, `<project>-dns`, with the service `(dns)` (other columns are
not shown here):

```
NAME          SERVICE  STATE
myapp-dns     (dns)    running
myapp-web-1   web      running
```

To turn it off, remove the setting (or write `discovery: hosts`) and do `up` again. `up` then removes the
DNS container when no service uses it.

## What a service can resolve in `dns` mode

A service resolves these names of each running service on a network that the two services share:

- the service name, for example `db`;
- the container name, for example `myapp-db-1`;
- the aliases of the service on that network (`networks: {back: {aliases: [database]}}`).

The address is the address on the shared network. Other names, for example `github.com`, go to the DNS of
the runtime.

The generated `/etc/hosts` of each service stays. It has `localhost`, the names of the container itself,
`extra_hosts` and `host.docker.internal` (the Mac). These names do not change.

Example:

```yaml
services:
  db:
    image: postgres:17
    networks: [back]
  web:
    image: myapp
    networks: [front, back]
  proxy:
    image: nginx
    networks: [front]
networks:
  front: {}
  back: {}
x-container-compose:
  discovery: dns
```

- `web` resolves `db` and `proxy`.
- `proxy` resolves `web`. It does not resolve `db`, because they share no network.
- `db` resolves `web`. Limit: `db` can also resolve `proxy` here. The address of `proxy` is not
  reachable from `db`. Docker Compose gives no address in this case.

The reason for the limit: each service asks the DNS server through its **first network**. The first
network is the network with the highest `priority`, then the first network name in alphabetical
sequence (not the sequence in the file). Thus the first network of `web` is `back`, the same as for
`db`. The answers on `back` include the other networks of the services whose first network is `back`,
so that `web` can resolve `proxy` on `front`. `db` gets the same answers. To prevent this, give `web`
`front` as its first network:

```yaml
  web:
    networks:
      front: {priority: 10}
      back: {}
```

## When the names change

- `up`, `start` and `restart` update the names. A service that starts waits until the DNS server has the
  names of the services that started before it.
- If you start or restart a container with the `container` command, the names change at the next `up`,
  `start` or `restart` of this tool.
- If the DNS container stops, no name resolves in the services, also no external name such as
  `github.com`. `up` starts it again, and each service
  then uses its new address. No service is made again.

## Check the names

Look at the names from a service, for example:

```bash
container compose exec web getent hosts db
```

Look at the log of the DNS container. Its name for `logs` and `ps` is `dns` (or `(dns)`, if the project
has a service named `dns`):

```bash
container compose logs dns
```

If a name does not resolve, see [TROUBLESHOOTING.md](TROUBLESHOOTING.md) ("A service cannot resolve the
name of another service").

## Limits and security

- The DNS container is on each network of the project, also on external networks. On an external network,
  a container of another project can ask it for the names and addresses of this project.
- The image comes from a third party. The tool uses only the pinned digest, and the container publishes no
  port, gets no environment value and no secret, and mounts only its own generated files (read-only).
  See SECURITY.md (T15).
- `down` removes the DNS container and its files.
- The runtime has a bug that can break its networks when a container on two networks stops last. The DNS
  container is on all networks of the project, so the tool stops all containers at the same time to
  avoid this. See [TROUBLESHOOTING.md](TROUBLESHOOTING.md) ("`up` stops at `network create`").
