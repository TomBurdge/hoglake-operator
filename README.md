# hoglake-operator

A Kubernetes operator for [hoglake](https://github.com/PostHog/hoglake). Apply a
`HoglakeCluster` and you get a running hoglake API server and web console, pointed at a
Postgres and an S3-compatible bucket you already have. A `HoglakeCatalog` creates a
catalog in that hoglake and keeps its retention options in sync.

This is an unofficial side project. It is not affiliated with or endorsed by PostHog.

## Install

```sh
kubectl apply -f https://github.com/TomBurdge/hoglake-operator/releases/download/<tag>/install.yaml
```

This installs the CRDs and the operator into the `hoglake-operator-system` namespace.

## Quickstart (development only)

The Postgres and S3 here are the end-to-end test's fixtures: single pods with no
persistent storage, so everything is lost when a pod restarts. For production, run
Postgres with [CloudNativePG](https://cloudnative-pg.io/) (or a managed Postgres) and use
real S3 or another durable object store.

```sh
git clone https://github.com/TomBurdge/hoglake-operator && cd hoglake-operator
kubectl create namespace hoglake-demo

# Postgres, S3 and the bucket `hoglake`
kubectl apply -n hoglake-demo -f test/e2e/fixtures/postgres.yaml -f test/e2e/fixtures/s3.yaml
kubectl apply -n hoglake-demo -f test/e2e/fixtures/s3-bucket.yaml
kubectl wait -n hoglake-demo --for=condition=complete job/s3-bucket --timeout=5m

# hoglake itself, then a catalog
kubectl apply -n hoglake-demo -f test/e2e/fixtures/cluster.yaml
kubectl wait -n hoglake-demo --for=condition=Ready hoglakecluster/lake --timeout=10m
kubectl apply -n hoglake-demo -f test/e2e/fixtures/catalog.yaml
kubectl get -n hoglake-demo hoglakeclusters,hoglakecatalogs

# The web console, at http://localhost:8080
kubectl port-forward -n hoglake-demo svc/lake-webui 8080:8080
```

## Reference

Both kinds are namespaced, in the API group `hoglake.tomburdge.github.io/v1alpha1`.
[`config/samples/`](config/samples/) has an example of each.

### HoglakeCluster

| Field | Required | Meaning |
|---|---|---|
| `spec.image` | yes | The hoglake server image. It must carry a tag or digest, and not `:latest`. There is no default: upgrading the operator never changes which hoglake runs. |
| `spec.replicas` | no | Server pods. Default 1. |
| `spec.postgres.jdbcURL` | yes | For example `jdbc:postgresql://pg:5432/hoglake`. |
| `spec.postgres.credentialsSecretRef.name` | yes | A Secret with the keys `username` and `password`. |
| `spec.s3.endpoint` | no | The S3 endpoint URL. Empty means AWS. |
| `spec.s3.region` | no | Empty means hoglake's default, `us-east-1`. |
| `spec.s3.pathStyle` | no | Unset means hoglake's default, `true`. |
| `spec.s3.credentialsSecretRef.name` | no | A Secret with the keys `accessKey` and `secretKey`. Unset means ambient credentials (the AWS SDK's default chain, including pod identity). |
| `spec.auth.mode` | no | `Disabled` (default) or `Local`. See [Auth](#auth). |
| `spec.webui.enabled` | no | Run the web console. Default `true`. |
| `spec.webui.image` | when enabled | The console image, with the same tag rules as `spec.image`. |
| `spec.serviceAccountName` | no | The server pods' ServiceAccount, for pod identity. Empty means the namespace's default. The operator doesn't create it. |
| `spec.env` | no | Extra environment for the server container. Variables the operator sets are refused: `HOGLAKE_JDBC_URL`, `HOGLAKE_DB_USER`, `HOGLAKE_DB_PASSWORD`, any `HOGLAKE_S3_*`, `HOGLAKE_AUTH_MODE`, `HOGLAKE_AUTH_SIGNING_KEY`, `HOGLAKE_AUTH_ISSUER`, `HOGLAKE_AUTH_AUDIENCE`, `HOGLAKE_AUTH_JWKS_URL`, `HOGLAKE_AUTH_JWKS_FILE`, `HOGLAKE_INSTANCE_NAME`, `HOGLAKE_PORT` and `HOGLAKE_MAINTENANCE_SERVICE`. |

What it creates, for a cluster named `lake`:

- Deployment and Service `lake-api`: the server, on port 8080. Pods roll with
  `maxUnavailable: 0`, and they roll again when a referenced Secret changes.
- Deployment and Service `lake-webui`: the console, on port 8080, when it is enabled.
- Secret `lake-signing-key`, under `Local` only.

Status:

- `status.version`: the server's version, from `GET /v1/info`.
- `status.endpoint`: the in-cluster API URL, `http://lake-api.<namespace>.svc.cluster.local:8080`.
- Condition `Ready`: True once the server Deployment is available, and the console's too
  when it is enabled. When it is False, the reason says why: `SecretNotFound` (the
  message names the Secret or the missing key), `InvalidSigningKey` or `Unavailable`.
- Condition `ConsoleUsable`: False under `Local`. See [Limitations](#limitations).

### HoglakeCatalog

| Field | Required | Meaning |
|---|---|---|
| `spec.clusterRef.name` | yes | A `HoglakeCluster` in the same namespace. It can't be changed. |
| `spec.name` | no | The hoglake catalog name, matching `^[a-z0-9][a-z0-9_-]{0,62}$`. Empty means `metadata.name`. Set it when the catalog name isn't a valid object name, such as `my_lake`. It can't be changed. |
| `spec.dataPath` | yes | The catalog's S3 location, such as `s3://hoglake/demo/`. It can't be changed. |
| `spec.snapshotRetentionSeconds` | no | How long hoglake keeps old snapshots. Unset means the operator leaves the current value alone. |
| `spec.consumerFloor` | no | hoglake's `consumer_floor` option. Unset means the operator leaves it alone. |

The operator creates the catalog if it doesn't exist, adopts it if it exists with the
same `data_path`, and checks it again every 5 minutes. Every write is attributed to
author `hoglake-operator` with the message `HoglakeCatalog <namespace>/<name>`.

Deleting a `HoglakeCatalog` leaves the catalog, and its data, in hoglake. A new object
with the same name and `dataPath` adopts it again. Deleting a `HoglakeCluster` doesn't
delete its catalogs either.

Condition `Ready` is True with reason `Synced`. Otherwise the reason is one of:

| Reason | Meaning |
|---|---|
| `ClusterNotFound`, `ClusterNotReady` | The operator waits, and sends hoglake nothing. |
| `Conflict` | Another `HoglakeCatalog` already claims this catalog on this cluster. The oldest object wins; the next oldest takes over when it is deleted, and applies its own options at once, retention included. Delete objects stuck in `Conflict` rather than leaving them waiting: re-creating the owner (for example with `kubectl replace --force`) hands the catalog to them. |
| `DataPathMismatch` | The catalog exists with a different `data_path`. The operator changes nothing. |
| `Refused` | hoglake refused the request; the message carries hoglake's error code and detail. |
| `BackendUnavailable` | hoglake answered 5xx or couldn't be reached. The operator retries with backoff. |

## Auth

`spec.auth.mode` is `Disabled` or `Local`, which the operator maps to hoglake's `off` and
`local`. The values aren't spelled `off` and `local` because `kubectl` reads YAML 1.1,
where a bare `off` is the boolean `false`, and `mode: off` would be refused as the wrong
type.

- **`Disabled`**: no checks. Anyone who can reach the server's port can do anything.
- **`Local`**: full enforcement. The operator generates a signing key into the Secret
  `<name>-signing-key` and never rotates it. It signs a short-lived token, bound to one
  catalog, for each call it makes. Deleting the Secret makes a new key, which invalidates
  every token already issued. Switching back to `Disabled` leaves the Secret in place.

To mint a token for a client, run hoglake's own CLI in the server pod, which already has
the key in its environment:

```sh
# A token for one catalog, with the scope read, write, maintenance or admin
kubectl exec -n hoglake-demo deploy/lake-api -- /app/bin/hoglake-server token mint --catalog demo=read
# An operator token for every catalog
kubectl exec -n hoglake-demo deploy/lake-api -- /app/bin/hoglake-server token mint --operator
```

**Security note.** Anyone who can read the Secret `<name>-signing-key`, or `exec` into
the server pod, can mint any token. Treat both permissions as admin over that hoglake.

## Limitations

- **The console can't list catalogs under `Local`.** It sends no token unless a separate
  login service is configured, and v0 doesn't provide one.
- **Every server replica runs hoglake's maintenance loops.** hoglake's locks make that
  safe, but extra replicas compete for each catalog's commit lock.
- **Image rollbacks aren't supported.** hoglake runs its database migrations at boot and
  they are one-way: an older image refuses a newer schema and crash-loops. With
  `maxUnavailable: 0` the old pods keep serving while that happens.
- **v0 can't drop catalogs, and can't set retention back to unlimited.** Removing
  `snapshotRetentionSeconds` stops the operator managing it, and hoglake keeps the last
  value.

## Tested hoglake images

Each operator release is tested against one pair of hoglake images, built from hoglake
commit `d510e91bddd2d9400718db6f5da76225093e153d` (2026-11-30):

- `ghcr.io/posthog/hoglake-server:d510e91bddd2d9400718db6f5da76225093e153d`
- `ghcr.io/posthog/hoglake-webui:d510e91bddd2d9400718db6f5da76225093e153d`

hoglake tags its images only by full commit SHA, and no main commit after 2026-11-30 has
images on GHCR.

## Development

You need Go 1.26, Docker and [kind](https://kind.sigs.k8s.io/).

```sh
make test               # unit tests and envtest
make lint
make test-e2e           # builds the image, runs it on a kind cluster, then deletes the cluster
make generate-client    # regenerates internal/hoglakeapi from third_party/hoglake/openapi.yaml
```

`third_party/hoglake/` holds files copied from hoglake at the tested commit, under
hoglake's own licence.

## Licence

MIT. See [LICENSE](LICENSE).
