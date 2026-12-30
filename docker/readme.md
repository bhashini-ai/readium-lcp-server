# Run Readium on ai-1 and ai-2

Build one image. Run two separate containers on each host with plain Docker.
No Compose, local database container, shared filesystem or frontend is needed.

| Container | Local port | Owns | Reads |
|---|---|---|---|
| `lcpserver` | 127.0.0.1:8989 | Issuing and signing licenses | `readium_lcp`, shared signing identity, local encrypted publications |
| `lsdserver` | 127.0.0.1:8990 | Status, registration and rights changes | `readium_lsd`; no signing key or publication mount |

Both hosts use the same PostgreSQL writer. Containers call each other via
`http://lcp:8989` and `http://lsd:8990` on the host-local `readium-books`
Docker bridge. Reader links always use `https://jnanavahini.bhashini.ai`.
The bridge is for trusted services only; the internal callbacks use Basic
authentication, not transport encryption.

**Profile gate:** this checkout builds the public Readium library. Select
`basic-test` explicitly for isolated test books only. It is not production
DRM, even with a real certificate. `1.0` requires a separately reviewed build
with the licensed production library and an appropriate signing identity.
A mismatched profile fails preflight. Do not route real books to a test build.

## 1. Prepare both hosts

Follow [PostgreSQL setup](../dbmodel/postgres/README.md) once per cluster,
including the database roles and grants. Use a DNS name matching the writer's
TLS certificate on port 5433. Verify that it resolves to the HA endpoint
from both Docker networks, not just from each host's /etc/hosts.

On **each host**, provision the real `/data2` mount and the following paths
before launching Docker. Neither script creates host storage or changes SELinux
labels. Use a private configuration version, for example `v1`. Never overwrite
a version in use. Provision the files with the approved secret manager, outside Git.

```text
/data2/books/publications/             encrypted files only, mounted read-only by LCP
/etc/jnanavahini/readium/v1/
  lcp/
    database.url                       LCP PostgreSQL URL
    db-ca.pem                          trusted database CA
    htpasswd                           inbound accounts for Books and LSD
    callback                           outbound account for notifying LSD
    signing.crt                        PEM signing certificate (leaf first)
    signing.key                        matching PEM private key
  lsd/
    database.url                       LSD PostgreSQL URL
    db-ca.pem                          trusted database CA
    htpasswd                           inbound account for LCP
    callback                           outbound account for updating LCP
```

- Use real directories, not symlinks. Keep the parent private; give the deployment
  account traversal and lock access. The mounted service directories must be
  readable/traversable by container UID:GID `10001:10001`, e.g. root:10001
  mode 0750, files 0440. Keep **only** the files shown in each directory.
  Give that UID read and traversal access to encrypted publications. Verify
  container access under SELinux without disabling enforcement or recursively
  relabeling shared directories.
- Each `database.url` contains a single URL. Replace the example host and
  password placeholder with the matching writer name and URL-encoded password.
  Do not add connection options; the server enforces TLS verification and timeouts.

```text
postgresql://lcp_app:PASSWORD@writer.example.org:5433/readium_lcp?sslrootcert=/run/readium/db-ca.pem
postgresql://lsd_app:PASSWORD@writer.example.org:5433/readium_lsd?sslrootcert=/run/readium/db-ca.pem
```

- Each `callback` is a single `username:password` line matching a bcrypt
  entry in the **other** service's htpasswd file. Use distinct credentials for
  each direction and Books. Preflight mounts the other password **hash file**
  temporarily to check the match without a write or a running peer.
- Provision **the same** LCP key and certificate on both hosts, not two newly
  generated pairs or a rotating NGINX certificate. Record the approved public
  fingerprint once, independently of the deployment targets:

```bash
openssl x509 -in signing.crt -outform DER | sha256sum
```

Do not mount uploads, scratch files or the previous experimental store.
Replication, file verification and publication activation remain separate
Books operations; a healthy container does not certify any particular book.

## 2. Build once

From the clean `cd` checkout on the trusted Linux build host, as the Docker
operator with private registry access:

```bash
bash scripts/test-docker.sh
bash scripts/test-postgres.sh -race -v
bash docker/dockerbuild.sh --publish
```

Run the native PostgreSQL suite on a test host with Go and PostgreSQL tools
if they are not installed on the builder. The shell simulation needs only Bash
and standard utilities. Omit `--publish` for local builds. The build uses
[readium.Dockerfile](readium.Dockerfile) and a Git archive of Go sources,
not the upstream cloud examples or local `lcp-builder:latest`. Do not run
`docker build .` from a checkout containing secrets.

Record the digest reported by the push. Put the following **non-secret**
release file outside the checkout, for example `$HOME/readium-v1.conf`.
Use the same file and script revision on both hosts. Replace both placeholders.
No shell commands, quotes, spaces around `=`, or `export` prefixes.

```text
IMAGE=registry.bhashini.ai/readium@sha256:<64 lowercase hex digits>
WRITER=writer.example.org
SIGNER_SHA256=<64 lowercase hex digits from the approved certificate>
PROFILE=basic-test
CONFIG=v1
```

## 3. Check, install and verify

As the Docker operator in `/home/shiva/git/readium-lcp-server`, run **check on
both hosts first**. It pulls the pinned image and starts disposable checks for
the signing identity, storage, callbacks and writable PostgreSQL schemas.
It does not serve requests, process notifications or change existing containers.

```bash
bash docker/dockerrun.sh check "$HOME/readium-v1.conf"
```

Install and verify **ai-1 first**, then repeat on **ai-2**. Stop on any failure.

```bash
bash docker/dockerrun.sh install "$HOME/readium-v1.conf"
bash docker/dockerrun.sh verify "$HOME/readium-v1.conf"
```

Install refuses occupied names. It starts real workers which can process
pending database operations. Verify checks the image reference, release labels,
live readiness and authenticated callbacks in both directions on **this host**.
It does not trigger issuance or contact the other host.

**Do not switch traffic yet.** The former LAN URLs do not reach loopback.
An authorized Books container needs a private route such as the same bridge
and service DNS; its own localhost is not the Docker host. NGINX must proxy
only the approved reader routes, not private administration, content listings
or the readiness endpoint. Do not serve Studio publications through a static
alias. Verify authorized downloads, publication replication, peer routing and
database promotion separately before cutover.

## 4. Replace one drained host

First stage and check the new release on both hosts. Verify the other host is
serving correctly. Withdraw the target from routing, pause submissions to it
and confirm active work has finished. The script neither drains traffic nor
elects a PostgreSQL primary. Do not run replacements concurrently across hosts.

```bash
bash docker/dockerrun.sh replace-drained "$HOME/readium-v2.conf"
bash docker/dockerrun.sh verify "$HOME/readium-v2.conf"
```

The launcher locks the local store, accepts only a healthy managed pair and
retains stopped `lcpserver.previous` and `lsdserver.previous` containers.
It attempts to restore the old IDs on activation failure and leaves failed
candidates stopped for inspection. A failed first install has no prior pair.
After any failure, keep the host out of routing, inspect container identities
and verify the previous release before restoring traffic. If interrupted during
a rename, reconcile names and IDs manually; do not blindly rerun.

After **both** hosts pass and the rollback window closes, remove only the
verified stopped previous containers by ID, separately. An existing previous
pair blocks another replacement. Retain prior configuration versions and
image digests for recovery. Never prune Docker or delete books as part of
deployment. A container rollback does not reverse committed database writes.

