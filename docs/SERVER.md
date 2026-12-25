# Run the Review server

| Document control | Value |
| --- | --- |
| Internal document revision | rev.3 |
| External document version | 1.0.0 (document edition) |
| Last edited | 2026-12-25T01:38:09Z |
| Status | Development candidate; not deployed or released |

`gc-review-server` serves the [API](API.md) and gives its operator the tasks that are not available over the network. You need your own PostgreSQL 18 server and your own GoreeCloud Identity issuer.

## Set up

1. **Build it.** `docker build -f cmd/gc-review-server/Containerfile -t gc-review-server .`, or `go build` in `cmd/gc-review-server`.
2. **Prepare the database.** Put the schema owner's URL in a private file and run `gc-review-server migrate -database-url-file FILE`. Repeat this after every update. It also creates the service, witness and privacy roles. Stop an older server first, and see [storage](STORAGE.md) for what else an update may need.
3. **Create the logins.** Give each its own password and role, for example `CREATE ROLE review_app LOGIN PASSWORD '...' IN ROLE goreecloud_review_service`. Use a separate login with `goreecloud_review_privacy` for erasure, and one with `goreecloud_review_witness` for the [witness](WITNESS.md).
4. **Register Review with Identity.** Use the generator in GoreeCloud/identity for the `review` service, its seven scopes and each client. The scopes need the founder's approval.
5. **Write the configuration** below, with `administrators` empty.
6. **Enroll people and services** with `gc-review-server enroll -config FILE -subject ID -name NAME`. The subject is the account's ID in Identity, never an email address. The command prints an actor ID.
7. **Add your own actor ID** to `administrators`, then run `check`, then `serve`.

## Configuration

```json
{
  "listen": "0.0.0.0:8443",
  "certificate_file": "/run/secrets/tls.crt",
  "key_file": "/run/secrets/tls.key",
  "database_url_file": "/run/secrets/database-url",
  "identity": {
    "issuer": "https://identity.example/realms/personal",
    "secret_file": "/run/secrets/identity-secret",
    "person_clients": ["review-app"],
    "service_clients": ["review-ci"]
  },
  "human_clients": ["review-app"],
  "administrators": ["actor-aaaaaaaaaaaaaaaaaaaaaaaaaa"]
}
```

- The file names secrets but never contains one. Secret files must be readable only by the server's user.
- Behind a proxy on the same machine, replace the certificate with `"behind_local_proxy": true` and listen on `127.0.0.1`. Any other address needs a certificate.
- Set `identity.ca_file` if the issuer uses a private certificate authority.
- `human_clients` must hold only apps that ask a person to confirm each decision. Never list one that an agent or script can operate.
- An unknown setting is an error, so a spelling mistake cannot be missed.

## What it refuses

The server does not start if the database is not up to date, if its database login could rewrite or erase records, if an administrator is not enrolled, or if Identity cannot be reached. If either goes down later, requests are refused and `/readyz` returns 503.

## Run it

Run it as an ordinary user. The container has no shell and only the program, public certificate authorities and the licenses of both. Give it a read-only file system, no capabilities and a private network.

On `SIGTERM` it stops accepting requests and finishes those it has, for up to 25 seconds. Give it at least 30 seconds before force. Restart it after replacing a certificate or secret.

Logs are JSON lines on standard error, without names, IDs, tokens or request content.

## Check the stored histories

`gc-review-server reindex -config FILE` verifies every history and corrects the index behind the lists. It ends with exit code 1 and names each history that fails. Do not delete anything then; compare it with the [witness](WITNESS.md).

## People

| Task | Command | Database login |
| --- | --- | --- |
| Enroll or rename | `enroll` | The service's own |
| Give someone their data | `export` | Privacy |
| Erase someone | `erase` | Privacy |
| Save the list of erased people | `erased` | Privacy |
| Repeat erasures after a restore | `erase -again LIST` | Privacy |

Read [personal data](PRIVACY.md) before erasing anyone. Erasing an administrator stops the server from starting until you remove them from the configuration.

## Language

GoreeCloud's first choice for services is Codi. On December 22, 2026 Codi had no networking or threads, so Review is written in Go. The Codi roadmap's services phase decides when a move can be considered.

## Limits

- Tests use Keycloak 26.8.4, the upstream release that GoreeCloud Identity imports. Identity tests its own build with the same login check.
- One Identity issuer per server.
- No live deployment, load test, automatic certificate reload or metrics yet.
