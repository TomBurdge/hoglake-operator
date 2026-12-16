# hoglake-operator v0 — design

Date: 2026-12-16 · Status: draft for approval · Tracking: kata `kq80`

## Intent

A Kubernetes operator, built with kubebuilder, that installs and runs
[PostHog/hoglake](https://github.com/PostHog/hoglake) and manages catalogs in it.

It is for people **outside PostHog** who want hoglake on their own cluster. It is an
open-source side project, done for fun and to learn kubebuilder and hoglake. Wide
adoption would be nice but is not the goal. The owner picks feature priority. "Good for
learning" is not a reason to add or drop a feature.

PostHog runs hoglake in production ("Gigahog") through a Helm chart in the private
`PostHog/charts` repo, with Kargo, Argo CD and KEDA. This operator is not a copy of that
setup and does not compete with it.

## Goals (v0)

1. Applying one `HoglakeCluster` resource gives a running hoglake API server and web
   console. It is pointed at a Postgres and an S3-compatible bucket the user already has.
2. A `HoglakeCatalog` resource creates a hoglake catalog through hoglake's REST API,
   and keeps its retention options in sync. Deleting the resource leaves the catalog in
   hoglake.
3. Auth mode `off` or `local`. Under `local` the operator generates and holds the signing
   key and signs its own tokens.

## Non-goals (v0)

These are on the later list, in no particular order:
- maintenance loops split into their own Deployments
- scheduled maintenance as a resource
- a resource that mints client tokens into Secrets and rotates them
- a Prometheus ServiceMonitor
- Gateway API `HTTPRoute`s for the API and console (not Ingress: the ingress-nginx
  controller is retired)
- autoscaling
- Hoglite backends
- millrace and hedgerow
- `HoglakeNamespace` and `HoglakeTable`
- tokens issued from Kubernetes RBAC, plus the console login service built on them
- `enforce` mode with the user's own identity provider (last)
- provisioning Postgres or object storage
- a Helm chart for the operator (kubebuilder's helm plugin can produce one later)
- `deletionPolicy: Delete` on catalogs. Hoglake can't empty most used catalogs today:
  it has no API to remove consumer offsets, new catalogs keep snapshots forever, and
  retirement of dropped tables is off by default. A drop would leave the object stuck in
  Terminating. Add it, with `Retain` as the default, once hoglake can empty a catalog.

Namespaces and tables are **not ruled out** as future resources. Nothing in v0 may make
them harder to add.

## Anti-goals

These count as failure even if everything else works:
- **Deleting data by accident.** In v0 the operator never drops a catalog and never
  deletes anything in S3.
- **Looking like an official PostHog project.** That rules out a `posthog.com` API group
  and PostHog branding.
- **Blocking a future RBAC feature.** See Auth.

## Facts about hoglake that shape this

All of these come from hoglake at commit `bb6e5de` (2026-12-16).

- **One server image, `ghcr.io/posthog/hoglake-server`.** It is Kotlin/JVM, runs as UID
  10001 and listens on port 8080.
  - It runs its database migrations **at boot**, under a Postgres advisory lock, so
    replicas don't race. No migration Job is needed.
  - Migrations are one-way. An older image refuses a newer schema and crash-loops. With
    `maxUnavailable: 0` the old pods keep serving.
- **Probes.** `GET /livez` is liveness and never touches the database. `GET /healthz` is
  readiness. Both must be called without a trailing slash, because `/healthz/` returns
  404.
- **Maintenance loops run inside the server.** With `HOGLAKE_MAINTENANCE_SERVICE` unset,
  each server process runs its own loops. Expiry, cleanup and the hydrator are on by
  default. Compaction, retirement and reindex are off.
  - Every replica runs every enabled loop. Hoglake's locks make that safe, but extra
    sweeps compete for each catalog's commit lock.
- **Console image, `ghcr.io/posthog/hoglake-webui`.** It is the nginx web server
  (`nginxinc/nginx-unprivileged`, inside hoglake's image, not an ingress controller) on port 8080, running
  as UID 101, with a static `GET /health`.
  - `HOGLAKE_API` points it at the server.
  - Under any real auth mode the console sends no token unless a separate login service
    is configured (`HOGLAKE_UI_AUTH_URL`). So under `local` the console loads but cannot
    list catalogs.
- **Image tags.** Both images are public on GHCR and tagged only by the **full 40-character
  commit SHA** (plus `latest`). There are no version tags.
  - Not every commit has images. The build runs only when that component changed, and
    the newest main commit (`bb6e5de`) has none.
- **Server configuration** is all environment variables:
  - Database: `HOGLAKE_JDBC_URL`, `HOGLAKE_DB_USER`, `HOGLAKE_DB_PASSWORD`.
  - S3: `HOGLAKE_S3_ENDPOINT` (blank means AWS), `HOGLAKE_S3_REGION` (default
    `us-east-1`), `HOGLAKE_S3_PATH_STYLE` (default `true`), and `HOGLAKE_S3_ACCESS_KEY` /
    `HOGLAKE_S3_SECRET_KEY`.
  - With both S3 keys set, the server's own S3 access is `static`. Without them it is
    `ambient`: the AWS SDK's default chain, which includes pod identity.
- **Catalog API.**
  - Names match `^[a-z0-9][a-z0-9_-]{0,62}$`.
  - `data_path` is set at create time and can never change. `data_path`s must not overlap
    (422).
  - Create (`createCatalog`) answers 201, or 409 `already_exists`.
  - `getCatalog` returns the catalog.
  - `patchCatalogOptions` can change only `snapshot_retention_seconds` (nullable; null
    means unlimited) and `consumer_floor`. Lowering retention requires `author` and
    `message`.
- **Dropping a catalog.** `dropCatalog` requires `author` and `message`.
  - It drops only an **empty** catalog. Otherwise it answers 409 `catalog_not_empty` with
    a `reason`, such as `live_namespaces` or `consumer_offsets`.
  - It never deletes anything under `data_path`.
- **`GET /v1/info`** needs no token and returns `version` and the build stamp.
- **Auth modes.**
  - `off` is the default: no checks, so anyone who can reach the port can do anything.
  - `local` is full enforcement, with the server's own ES256 key, set through
    `HOGLAKE_AUTH_SIGNING_KEY`, as the only trusted issuer.
  - That key is a private P-256 JWK, base64url-encoded, in the format
    `hoglake token keygen` prints. The issuer and audience both default to `hoglake`.
- **Tokens.**
  - Each token grants scopes per catalog: `read < write < maintenance < admin`.
  - An `operator` token with a `cat` binding acts as admin on the named catalogs only,
    and can create only those.
  - The token format is pinned by `server/src/test/resources/oauth/contract-vectors.json`.
- **One issuer per server.** Hoglake does not plan to support more than one.
- **The API spec** is OpenAPI 3.0.3 at `server/src/main/resources/openapi/hoglake.yaml`,
  with 96 operations. Hoglake treats it as the single source of truth.

## Approaches considered

Most of the how is fixed by kubebuilder and by decisions already made: Go; one API group;
two kinds; one manager binary; Kubernetes objects built in Go rather than by wrapping a
chart; tokens signed in Go. The one real choice was how the catalog controller calls
hoglake's REST API:

- **A. A hand-written client** of about 5 calls. It is small and easy to read. But it
  drifts without anyone noticing when hoglake changes, and every future resource means
  more calls written by hand.
- **B. A client generated from hoglake's OpenAPI spec** with oapi-codegen. It is filtered
  to the operations used, and the spec copy is pinned to the same commit as the default
  server image. Requests and errors are typed, and future resources add operation IDs.
  The cost is a code-generation step and generated code to read past.

**Picked: B** (owner's decision). Namespace and table resources are on the later list and
need many more endpoints. Pinning the spec and the image to one commit keeps the client
and server in step.

Signing tokens by running `hoglake token mint` in a pod was rejected. It needs a JVM pod
per token, and the later RBAC feature needs signing in Go anyway.

## Decisions

### Project

- **Name.** The repo is `hoglake-operator`; the local folder is renamed from
  `posthog-operator`. The Go module is `github.com/TomBurdge/hoglake-operator`.
- **Domain and group.** The kubebuilder domain is `tomburdge.github.io`, so the API group
  is `hoglake.tomburdge.github.io`.
- **Versions.** The API version is `v1alpha1`. The first release is called **v0**.
- **Licence.** MIT, matching hoglake. Scaffold with `kubebuilder init --license none`
  and an MIT header in `hack/boilerplate.go.txt`. The copied hoglake files under
  `third_party/hoglake/` keep hoglake's own MIT `LICENSE` beside them.
- **Scaffolding** uses kubebuilder's defaults: kustomize under `config/`, `make deploy`,
  `make build-installer` for a single install YAML, and the default `test/e2e` layout.

### `HoglakeCluster` (namespaced)

Example:

```yaml
apiVersion: hoglake.tomburdge.github.io/v1alpha1
kind: HoglakeCluster
metadata: { name: lake, namespace: data }
spec:
  image: ghcr.io/posthog/hoglake-server:<sha>   # required
  replicas: 1                                    # optional; default 1
  postgres:
    jdbcURL: jdbc:postgresql://pg:5432/hoglake
    credentialsSecretRef: { name: pg-creds }     # keys: username, password
  s3:
    endpoint: http://minio:9000                  # optional; blank = AWS
    region: us-east-1                            # optional
    pathStyle: true                              # optional
    credentialsSecretRef: { name: s3-creds }     # optional; keys: accessKey, secretKey.
                                                 # absent = ambient (pod identity)
  auth:
    mode: Disabled                               # Disabled | Local; default Disabled
  webui:
    enabled: true                                # default true
    image: ghcr.io/posthog/hoglake-webui:<sha>   # required when enabled
  serviceAccountName: lake-api                   # optional; for pod identity (IRSA, GKE).
                                                 # absent = the namespace's default
  env: []                                        # extra env for the server container
status:
  observedGeneration: 3
  version: "1.4.0"                               # from GET /v1/info
  endpoint: http://lake-api.data.svc:8080
  conditions: [ { type: Ready, ... } ]
```

What the controller creates:

- **Server Deployment `<name>-api` and Service `<name>-api` (port 8080).**
  - Liveness probe on `/livez`, readiness probe on `/healthz`.
  - `RollingUpdate` with `maxUnavailable: 0`, and `runAsNonRoot`.
  - It sets `HOGLAKE_INSTANCE_NAME=<name>`, plus the database, S3 and auth variables from
    the spec. Secrets are passed with `valueFrom.secretKeyRef`.
- **Webui Deployment `<name>-webui` and Service `<name>-webui` (port 8080)**, created
  when `webui.enabled`.
  - It sets `HOGLAKE_API=http://<name>-api.<ns>.svc.cluster.local:8080`, and probes on
    `/health`.
  - The address must be fully qualified: the console's nginx resolver ignores search
    domains (`webui/nginx.conf.template`).
- **Secret `<name>-signing-key`**, created when `auth.mode: local` and missing.
  - It holds one generated key in `hoglake token keygen`'s format. The server gets it as
    `HOGLAKE_AUTH_SIGNING_KEY`.
  - The operator never rotates it. Deleting the Secret creates a new key, which makes
    every client token already issued invalid.
  - Switching back to `off` leaves the Secret in place.
- **Restart on Secret change.** Every child carries an owner reference to the
  `HoglakeCluster`. The pod template carries a hash of the referenced Secrets' data, so
  changing a Secret rolls the pods.

Rules:

- **Images are required; the operator has no default.** Upgrading the operator never
  changes which hoglake runs, so hoglake's one-way migrations only run when the user
  edits `spec.image`.
  - A CEL rule requires `webui.image` when `webui.enabled`.
  - A CEL rule refuses images tagged `:latest` or untagged (which means `latest`). Those
    would move hoglake forward, migrations included, whenever a pod restarts.
- **`env` cannot override what the operator owns.** A CEL rule refuses entries named
  `HOGLAKE_JDBC_URL`, `HOGLAKE_DB_USER`, `HOGLAKE_DB_PASSWORD`, `HOGLAKE_S3_*`,
  `HOGLAKE_AUTH_MODE`, `HOGLAKE_AUTH_SIGNING_KEY`, `HOGLAKE_AUTH_ISSUER`,
  `HOGLAKE_AUTH_AUDIENCE`, `HOGLAKE_AUTH_JWKS_URL`, `HOGLAKE_AUTH_JWKS_FILE`,
  `HOGLAKE_INSTANCE_NAME`,
  `HOGLAKE_PORT` or `HOGLAKE_MAINTENANCE_SERVICE`. Splitting out maintenance loops is a
  later feature. Under `local`, a custom issuer or audience would make the server refuse
  the operator's tokens, and either JWKS setting stops the server from booting.
- **Replicas above 1 are allowed.** Every replica runs the default maintenance loops; the
  docs say so.
- **Status.**
  - `Ready` means the server Deployment is available, and the webui's too, when enabled.
  - `version` comes from `GET /v1/info`, read in-cluster through the Service. If that
    call fails, the controller leaves `version` unchanged and does not fail the
    reconcile.
  - When `auth.mode: local` and the webui is enabled, a condition states that the console
    can't list catalogs without a login service.

### `HoglakeCatalog` (namespaced)

Example:

```yaml
apiVersion: hoglake.tomburdge.github.io/v1alpha1
kind: HoglakeCatalog
metadata: { name: demo, namespace: data }
spec:
  clusterRef: { name: lake }          # a HoglakeCluster in the same namespace
  name: demo                          # optional; defaults to metadata.name; immutable
  dataPath: s3://bucket/demo/         # immutable
  snapshotRetentionSeconds: 86400     # optional; omitted = operator leaves it alone
  consumerFloor: true                 # optional; omitted = operator leaves it alone
status:
  observedGeneration: 2
  catalogName: demo
  conditions: [ { type: Ready, ... } ]
```

Field rules:

- `spec.name` uses hoglake's pattern. It exists because hoglake allows `_` and Kubernetes
  object names don't.
- `spec.name`, `spec.dataPath` and `spec.clusterRef` are immutable. A CEL rule enforces
  `self == oldSelf`.
- **RBAC later** grants by object name (`resourceNames`), and the operator maps that to
  `spec.name`.

Reconcile:

1. **Find the cluster.** Look up the `HoglakeCluster`. If it is missing or not Ready, set
   `Ready=False` with a reason and requeue.
2. **Get a token.** Under `local`, sign a short-lived bound operator token. It carries
   `ten=operator`, `cat={<name>: ["admin"]}`, `iss` and `aud` both `hoglake`,
   `sub=hoglake-operator`, a random `jti`, `exp` about 5 minutes out, and a `kid` equal
   to the RFC 7638 thumbprint's first 8 bytes in hex. Under `off`, send no token.
3. **Create or adopt.** Call `getCatalog`.
   - On 404, call `createCatalog`.
   - If the catalog exists with the same `data_path`, **adopt** it.
   - If it exists with a different `data_path`, set `Ready=False`
     (`DataPathMismatch`) and do nothing else.
   - A 422 overlap goes into status as is.
4. **One object per catalog.** If another `HoglakeCatalog` in this namespace already
   claims the same `spec.name` on the same cluster, set `Ready=False` (`Conflict`). A
   field index on `clusterRef` plus `spec.name` makes this cheap.
5. **Sync options.** `getCatalogOptions`, then `patchCatalogOptions` for any field set in
   the spec that differs. The operator always sends `author=hoglake-operator` and
   `message="HoglakeCatalog <ns>/<name>"`.
6. **Report.** Set `Ready=True`. hoglake has no change notifications, so the controller
   re-syncs periodically (default 5 minutes) to catch drift.

Errors:

- Hoglake's typed `error` code goes into the condition's reason or message.
- 503 responses are retried with backoff.
- On `commit_outcome_unknown` from a create, the controller re-reads with `getCatalog`
  before deciding anything, as the API spec says.

Deletion:

- **No finalizer in v0.** Deleting a `HoglakeCatalog` removes only the Kubernetes object.
  The catalog stays in hoglake, and a new object with the same name and `dataPath`
  adopts it again.
- `HoglakeCluster` has **no** finalizer and does **not** own catalogs, so catalogs are
  never deleted together with their cluster.
- A later `deletionPolicy: Delete` adds a finalizer only to objects that ask for it, so
  v0 objects stay compatible.

The spec leaves room for **unlimited retention** later. In v0, removing
`snapshotRetentionSeconds` stops the operator managing it and hoglake keeps the last
value. Setting retention back to unlimited through the operator is not in v0.

### Auth

- **Spelling.** The resource says `Disabled` and `Local`, which the operator maps to
  hoglake's `off` and `local`. A bare `off` in YAML parses as the boolean `false` (YAML
  1.1, which kubectl uses), so `mode: off` would be refused as the wrong type.
- **v0 supports `off` and `local` only.** Under `local` the operator is the only holder
  of the key, apart from the server pod.
- **Client tokens in v0** are minted by hand:
  `kubectl exec deploy/<name>-api -- /app/bin/hoglake-server token mint …`. The key is
  already in that container's environment.
- **Security note for the docs:** anyone who can read `<name>-signing-key` or `exec` into
  the server pod can mint any token, so those permissions are effectively admin.
- **Compatibility with the later RBAC feature.**
  - Hoglake trusts whatever is signed with its key, so a future operator-side issuer
    signs with the same key and hoglake needs no changes.
  - It would grant access through custom verbs (`read`, `write`, `maintenance`, `admin`)
    on `hoglakecatalogs` with `resourceNames`, checked by `SubjectAccessReview`.
  - Because hoglake trusts only one issuer, RBAC and `enforce` with your own identity
    provider cannot both be on for one cluster.

### Hoglake API client

- **Spec copy.** `third_party/hoglake/openapi.yaml` holds the spec, copied from the pinned
  hoglake commit. `make generate-client` runs oapi-codegen.
  - It is configured with `include-operation-ids` for `createCatalog`, `getCatalog`,
    `getCatalogOptions`, `patchCatalogOptions` and `getInstanceInfo`.
  - Output goes to `internal/hoglakeapi/`, and the generated code is committed.
- **One pin, for testing and docs.** Each operator release is tested against one
  hoglake commit.
  - The spec copy and the server image come from that commit. The webui image is the
    newest webui image at or before it.
  - Picked: `d510e91bddd2d9400718db6f5da76225093e153d` (2026-11-30). It's the newest main
    commit with both images on GHCR. No main commit after 2026-11-30 has a GHCR image,
    so check whether upstream still publishes there before the next pin.
  - The kind fixtures, the README quickstart and each release's notes name that image
    pair, so users can copy known-good tags.
  - Nothing in the operator's code defaults to these images.

### Tests

- **Unit tests.**
  - Token signing is tested against hoglake's `contract-vectors.json`, copied into
    `third_party/hoglake/`. No vector matches the operator's exact token (bound to one
    catalog, no `org`). Test against `operator_provisioner` with the published test key,
    plus a check that mirrors `LocalIssuer.operatorClaims`, which the verifier also
    accepts.
  - Key generation is checked to produce what hoglake's `LocalSigningKey` parser accepts.
  - The rendered Deployment, Service and Secret objects are checked.
- **envtest** runs each controller against a fake hoglake (`httptest`). It covers create,
  adopt, data_path mismatch, the conflict between two objects, option sync, deleting the object
  (the catalog is left alone), a missing cluster, and 503 backoff.
- **End to end on kind** (`test/e2e`):
  - Fixtures install Postgres (`postgres:18`) and S3 (the `pgsty/silo` MinIO build that
    hoglake's own compose file pins), plus the operator.
  - The test applies a `HoglakeCluster` and a `HoglakeCatalog`, then checks through the
    API that the catalog exists, under both `off` and `local`.
  - It deletes the object and checks the catalog is still in hoglake, then re-applies it
    and checks it is adopted.

### Release and CI

- **CI** (GitHub Actions) runs on every PR: lint, unit tests, envtest, and the kind
  end-to-end test.
- **A release** starts from a `v0.x.y` tag. It:
  - builds the operator image for amd64 and arm64;
  - pushes it to `ghcr.io/tomburdge/hoglake-operator:<tag>`;
  - runs `make build-installer` with that image;
  - attaches `dist/install.yaml` to the GitHub release.
- **The quickstart** installs the operator with
  `kubectl apply -f https://github.com/TomBurdge/hoglake-operator/releases/download/<tag>/install.yaml`.

### Docs

- **README quickstart.** It uses the same fixtures as the end-to-end test, marked as
  development only. For production it points to CloudNativePG and real S3.
- **Docs to write:** the auth security note, the console limitation under `local`, the
  maintenance loops running on every replica, and the fact that hoglake migrations are
  one-way (so rolling back the image is not supported).

## Left to the builder

- `serviceAccountName` is the user's own ServiceAccount (my call); the operator creates
  none and needs no ServiceAccount permissions.
- Go library choices (JOSE/JWT, a hash helper) and the exact oapi-codegen configuration.
- Condition reason names beyond those named above, Event wording, and requeue intervals.
- Resource requests and limits for the two containers (start from hoglake's compose file
  and the JVM defaults; make them configurable only if testing shows a need).
- How to organise the kind fixtures (plain manifests are fine).
- Folder rename and `.kata.toml` project name: do these first, outside a running agent
  session if needed.
