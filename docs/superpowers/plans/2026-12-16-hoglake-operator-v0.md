# hoglake-operator v0 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A kubebuilder operator that runs hoglake (`HoglakeCluster`) and manages its catalogs (`HoglakeCatalog`), released as a GHCR image plus `install.yaml`.

**Architecture:** One manager binary with two controllers.
- **Cluster controller.** It renders the server and webui Deployments and Services in Go. Under `Local` auth it also renders a signing-key Secret.
- **Catalog controller.** It calls hoglake's REST API through a client generated from hoglake's OpenAPI spec. Under `Local` auth it signs a short-lived, catalog-bound ES256 operator token for each call.

**Tech Stack:**
- Go 1.26, kubebuilder v4.16 (`go/v4`), controller-runtime v0.25
- oapi-codegen v2, go-jose v4
- envtest, Ginkgo/Gomega (scaffold), kind, GitHub Actions

**Spec:** `docs/superpowers/specs/2026-12-16-hoglake-operator-design.md`. Read it before starting any task.

## Global Constraints

These values are copied from the spec. Every task's requirements include this section.

**Project**
- **Go module and scaffold.** Module `github.com/TomBurdge/hoglake-operator`; kubebuilder `--domain tomburdge.github.io`, `--project-name hoglake-operator`.
- **API group and version.** Group `hoglake` (so `hoglake.tomburdge.github.io`), version `v1alpha1`. Both kinds are namespaced.
- **Go version.** The scaffold declares `go 1.26.0`. The local Go is 1.25.4, so it relies on `GOTOOLCHAIN=auto` (the default) to fetch 1.26.
- **Licence.** MIT. Every file carries the header that `kubebuilder init --license-file` installs.

**Images**
- **Hoglake pin.** Commit `d510e91bddd2d9400718db6f5da76225093e153d`, with these images:
  - `ghcr.io/posthog/hoglake-server:d510e91bddd2d9400718db6f5da76225093e153d`
  - `ghcr.io/posthog/hoglake-webui:d510e91bddd2d9400718db6f5da76225093e153d`
- **No image defaults.** The pinned images appear only in tests, fixtures, samples and docs, never as a default in code.
- **Image tags.** A hoglake image tagged `:latest`, or with no tag or digest, is refused.
- **Operator image.** `ghcr.io/tomburdge/hoglake-operator`, with release tags `v0.x.y`.

**Catalog safety**
- **Never drop or delete.** The operator never calls `dropCatalog` and never touches S3. There are no finalizers in v0.
- **Attribution.** Every hoglake write sends `author` `hoglake-operator` and `message` `HoglakeCatalog <namespace>/<name>`.

**Workloads**
- **Child names.** `<name>-api` for the server Deployment and Service, `<name>-webui` for the webui Deployment and Service, and `<name>-signing-key` for the Secret, which has the key `signingKey`.
- **Secret keys.** Postgres Secret: `username`, `password`. S3 Secret: `accessKey`, `secretKey`.
- **Server container.**
  - Port 8080, named `http`.
  - Liveness probe `/livez`, readiness probe `/healthz`, both without a trailing slash.
  - `RollingUpdate` with `maxUnavailable: 0`, and `runAsNonRoot: true`.
- **Webui container.** Port 8080, probe `/health`, and `HOGLAKE_API=http://<name>-api.<namespace>.svc.cluster.local:8080`.
- **Auth spelling.** The spec says `Disabled` and `Local`, mapped to `HOGLAKE_AUTH_MODE` `off` and `local`.
- **`env` blocklist.** A user-supplied `env` entry may not be named any of these:
  - `HOGLAKE_JDBC_URL`, `HOGLAKE_DB_USER`, `HOGLAKE_DB_PASSWORD`, or any name starting with `HOGLAKE_S3_`
  - `HOGLAKE_AUTH_MODE`, `HOGLAKE_AUTH_SIGNING_KEY`, `HOGLAKE_AUTH_ISSUER`, `HOGLAKE_AUTH_AUDIENCE`, `HOGLAKE_AUTH_JWKS_URL`, `HOGLAKE_AUTH_JWKS_FILE`
  - `HOGLAKE_INSTANCE_NAME`, `HOGLAKE_PORT`, `HOGLAKE_MAINTENANCE_SERVICE`

**Operator token**
- **Header.** `{"alg":"ES256","kid":<kid>,"typ":"JWT"}`. The `kid` is the RFC 7638 thumbprint, first 8 bytes, in hex.
- **Claims.**
  - `iss` `"hoglake"`, `aud` `["hoglake","hoglite"]`, `sub` `"hoglake-operator"`
  - `jti`: a UUIDv4
  - `ten` `"operator"`, `org` `"local"`, `cat` `{"<catalog>":["admin"]}`, `cli` `"hoglake-operator"`
  - `iat` = `nbf` = now, and `exp` = now + 300
- **Key format.** The signing key is the base64url encoding (no padding) of the JSON `{"kty":"EC","crv":"P-256","kid":…,"d":…,"x":…,"y":…}`.

**Catalog API**
- **Base URL.** `<server>/v1`. The spec's `servers` entry is `/v1`.
- **Re-sync.** Every 5 minutes after a successful sync.

**Process**
- **kata.** Track work in kata as `AGENTS.md` says.
- **Commits.** Commit on branch `v0` (see Task 1). Never push, and never create anything on GitHub. The owner does that in Task 9.

## Review Focus

1. **A referenced Secret is missing, or lacks a key.** Expected: the `HoglakeCluster` shows `Ready=False`, reason `SecretNotFound`, naming the Secret. It recovers by itself when the Secret appears. *(Task 6 test.)*
2. **A catalog is applied while its cluster isn't Ready yet.** Expected: `Ready=False`, reason `ClusterNotReady`, with no request sent to hoglake. It becomes `Synced` once the cluster is Ready. *(Task 7 test.)*
3. **The `HoglakeCluster` is deleted while catalogs remain.** Expected: the catalogs show `ClusterNotFound`, and deleting one finishes at once, with no request to hoglake. *(Task 7 test.)*
4. **Auth is switched from `Disabled` to `Local` on a live cluster.** Expected: the signing-key Secret appears, the server pod template's secret hash changes, and the catalog controller sends bearer tokens from then on. *(Task 6 and Task 7 tests.)*
5. **One catalog is claimed by two objects by different routes.** One object is named `demo`; the other is named something else, with `spec.name: demo`. Expected: the older object owns it and the newer one gets `Conflict`. Deleting the owner hands the catalog to the other. *(Task 7 test.)*

---

### Task 1: Bootstrap the repository and scaffold

**Files:**
- Create: `LICENSE`, `hack/mit-header.go.txt`, and the kubebuilder scaffold (`cmd/`, `api/v1alpha1/`, `internal/controller/`, `config/`, `test/`, `Makefile`, `Dockerfile`, `.github/workflows/{lint,test,test-e2e}.yml`)
- Modify: `.kata.toml` (`name = "hoglake-operator"`), `.gitignore` (must still contain `.kata.local.toml`)

**Interfaces:**
- Produces: the kubebuilder project, with empty `HoglakeCluster` and `HoglakeCatalog` types and controllers.

- [ ] **Step 0 (owner, before the session):** Run `mv ~/Documents/posthog-operator ~/Documents/hoglake-operator`, then start the execution session in `~/Documents/hoglake-operator`.
- [ ] **Step 1: Initial commit on `main`.**
  - Run `git branch -m master main`.
  - Set `name = "hoglake-operator"` in `.kata.toml`, then check that `kata search "hoglake" --agent` still lists `kq80`. If it doesn't, revert the edit and note it on `kq80`.
  - Run `git add .gitignore .kata.toml AGENTS.md docs && git commit -m "docs: hoglake-operator v0 design and plan"`.
  - Run `git switch -c v0`.
  - Create and claim a kata issue "Implement hoglake-operator v0" with `--parent kq80`, and close `kq80` with `--commit <sha of the docs commit>`.
- [ ] **Step 2: Write `LICENSE`** as the standard MIT text, `Copyright (c) 2026 TomBurdge`. Write `hack/mit-header.go.txt` as:
  ```
  /*
  Copyright 2026 TomBurdge.

  Licensed under the MIT License. See LICENSE in the project root.
  */
  ```
- [ ] **Step 3: Scaffold.**
  - Run `kubebuilder init --domain tomburdge.github.io --repo github.com/TomBurdge/hoglake-operator --project-name hoglake-operator --license-file hack/mit-header.go.txt`.
  - Then run `kubebuilder create api --group hoglake --version v1alpha1 --kind HoglakeCluster --resource --controller`, and the same for `--kind HoglakeCatalog`.
  - Check that `.gitignore` still has `.kata.local.toml`.
- [ ] **Step 4: Verify.** Run `make test && make lint`. Expected: both exit 0. These are the scaffold's own tests.
- [ ] **Step 5: Commit.** `git add -A && git commit -m "chore: scaffold kubebuilder project (MIT)"`

### Task 2: API types, validation rules and samples

**Files:**
- Modify: `api/v1alpha1/hoglakecluster_types.go`, `api/v1alpha1/hoglakecatalog_types.go`
- Modify: `config/samples/hoglake_v1alpha1_hoglakecluster.yaml`, `config/samples/hoglake_v1alpha1_hoglakecatalog.yaml`
- Test: `internal/controller/validation_test.go`. It uses the scaffold's envtest suite in `internal/controller/suite_test.go`.

**Interfaces:**
- Produces, in `api/v1alpha1`:
  - `type AuthMode string`, with constants `AuthModeDisabled = "Disabled"` and `AuthModeLocal = "Local"`.
  - `HoglakeClusterSpec`, with these JSON fields:
    - `image string` (required)
    - `replicas *int32` (default 1, minimum 1)
    - `postgres PostgresSpec` (required): `jdbcURL string` (required) and `credentialsSecretRef corev1.LocalObjectReference` (required)
    - `s3 S3Spec` (required): `endpoint string`, `region string`, `pathStyle *bool` and `credentialsSecretRef *corev1.LocalObjectReference`
    - `auth AuthSpec`: `mode AuthMode`, an enum of `Disabled` and `Local`, default `Disabled`
    - `webui WebuiSpec`: `enabled *bool` (default true) and `image string`
    - `serviceAccountName string`
    - `env []corev1.EnvVar`
  - `HoglakeClusterStatus`: `observedGeneration int64`, `version string`, `endpoint string`, `conditions []metav1.Condition`.
  - `HoglakeCatalogSpec`: `clusterRef corev1.LocalObjectReference` (required), `name string`, `dataPath string` (required, `minLength=1`), `snapshotRetentionSeconds *int64` (minimum 1), `consumerFloor *bool`.
  - `HoglakeCatalogStatus`: `observedGeneration int64`, `catalogName string`, `conditions []metav1.Condition`.
  - `func (c *HoglakeCatalog) CatalogName() string` returns `spec.name`, or `metadata.name` when that's empty.
  - Condition type constants `ConditionReady = "Ready"` and `ConditionConsoleUsable = "ConsoleUsable"`.
  - Print columns: Ready and Version for clusters; Ready and Catalog for catalogs.

- [ ] **Step 1: Write the failing table test** `TestValidation` in `validation_test.go`. It creates each object in envtest and asserts it's accepted, or rejected with an error containing the given text.

  | Case | Expect |
  |---|---|
  | valid cluster with server and webui images `:d510e91…` | accepted |
  | cluster image `ghcr.io/posthog/hoglake-server` | rejected, `untagged` |
  | cluster image `ghcr.io/posthog/hoglake-server:latest` | rejected, `latest` |
  | cluster image `localhost:5000/hoglake-server` | rejected, `untagged` |
  | cluster image `localhost:5000/hoglake-server:abc` | accepted |
  | cluster image `ghcr.io/posthog/hoglake-server@sha256:<64 hex>` | accepted |
  | cluster without `webui` block | rejected, `webui.image is required unless webui.enabled is false` |
  | cluster with `webui: {enabled: false}` and no webui image | accepted |
  | `auth.mode: off` (written as YAML, decoded with `sigs.k8s.io/yaml`) | rejected |
  | `auth.mode: Local` | accepted |
  | `env` entry `HOGLAKE_S3_REGION` | rejected, `operator-owned` |
  | `env` entry `HOGLAKE_AUTH_ISSUER` | rejected, `operator-owned` |
  | `env` entry `HOGLAKE_COMPACTION_INTERVAL_MS` | accepted |
  | catalog named `demo`, no `spec.name` | accepted |
  | catalog named `my.lake`, no `spec.name` | rejected, `spec.name` |
  | catalog named `my-lake`, `spec.name: my_lake` | accepted |
  | catalog with `spec.name: Bad` | rejected (pattern `^[a-z0-9][a-z0-9_-]{0,62}$`) |
  | update `spec.dataPath` | rejected, `immutable` |
  | update `spec.clusterRef.name` | rejected, `immutable` |
  | add `spec.name` after create | rejected, `immutable` |
  | update `snapshotRetentionSeconds` | accepted |

  Also add `TestSamplesAreValid`, which decodes both `config/samples/*.yaml` files and creates them in envtest.
- [ ] **Step 2: Run it and check it fails.** Run `make test`. Expected: `TestValidation` fails, because the scaffold's types have no validation rules.
- [ ] **Step 3: Implement the types** with kubebuilder markers. Rules use `+kubebuilder:validation:XValidation` (CEL):
  - **Image rules.** `!self.endsWith(':latest')`, plus "has a tag or digest after the last `/`". Apply both to `spec.image`, and to `spec.webui.image` when it's set.
  - **Webui rule** on the spec: webui is disabled, or `has(self.webui.image)`. Default `webui` to `{}` so `enabled` defaults to `true`.
  - **`env` rule.** Every name is outside the blocklist in Global Constraints, and doesn't start with `HOGLAKE_S3_`.
  - **Catalog name rule** at the root: `has(self.spec.name) || self.metadata.name.matches('^[a-z0-9][a-z0-9_-]{0,62}$')`.
  - **Immutability rules** for `dataPath`, `clusterRef` and the presence and value of `name`, using `self == oldSelf`.

  Fill in the samples with namespace `default`, cluster `lake`, catalog `demo`, `dataPath: s3://hoglake/demo/`, and the pinned images.
- [ ] **Step 4: Run the tests and check they pass.** Run `make manifests generate test`. Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "feat(api): HoglakeCluster and HoglakeCatalog types with validation"`. Include new files.

### Task 3: Vendored hoglake files and the generated API client

**Files:**
- Create: `third_party/hoglake/openapi.yaml`, `third_party/hoglake/contract-vectors.json`, `third_party/hoglake/LICENSE`, `third_party/hoglake/PIN`
- Create: `hack/oapi-codegen.yaml`, `internal/hoglakeapi/hoglakeapi.gen.go`
- Modify: `Makefile`, adding a `generate-client` target. It isn't part of `make generate`, because the generated code is committed.
- Test: `internal/hoglakeapi/client_test.go`

**Interfaces:**
- Produces: package `hoglakeapi`, with `NewClientWithResponses(server string, opts ...ClientOption)`. Generated methods cover only these operation IDs: `createCatalog`, `getCatalog`, `getCatalogOptions`, `patchCatalogOptions` and `getInstanceInfo`.

- [ ] **Step 1: Fetch the pinned files.** Run `curl -fsSL https://raw.githubusercontent.com/PostHog/hoglake/d510e91bddd2d9400718db6f5da76225093e153d/<path>` for each file:
  - `server/src/main/resources/openapi/hoglake.yaml`
  - `server/src/test/resources/oauth/contract-vectors.json`
  - `LICENSE`

  Then write `PIN` containing the commit SHA.
- [ ] **Step 2: Write the failing test** `TestCreateCatalogSendsHoglakeShape`. An `httptest` server asserts:
  - the request is `POST /v1/catalogs`;
  - the JSON body has exactly `name=demo`, `data_path=s3://hoglake/demo/`, `author=hoglake-operator` and `message=HoglakeCatalog default/demo`.

  It answers 201 with `{"name":"demo","data_path":"s3://hoglake/demo/","head_snapshot_id":0,"schema_version":0}`. The test asserts that `resp.JSON201.Name == "demo"`, calling the client with `server = ts.URL + "/v1"`.
- [ ] **Step 3: Run it and check it fails.** Run `go test ./internal/hoglakeapi/`. Expected: a compile failure, because the package doesn't exist yet.
- [ ] **Step 4: Generate.**
  - Run `go get -tool github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@latest`.
  - Write the config: package `hoglakeapi`, models plus client, and `output-options.include-operation-ids` set to the five IDs.
  - Add `generate-client: ; go tool oapi-codegen -config hack/oapi-codegen.yaml third_party/hoglake/openapi.yaml`.
  - Run `make generate-client`.
  - If oapi-codegen rejects the spec, record the error on the kata issue and fix it with `output-options` settings, not by editing the vendored spec.
- [ ] **Step 5: Run the tests and check they pass.** Run `go build ./... && go test ./internal/hoglakeapi/`. Expected: PASS.
- [ ] **Step 6: Commit.** `git add third_party hack internal/hoglakeapi Makefile go.mod go.sum && git commit -m "feat: generated hoglake API client pinned to d510e91"`

### Task 4: Signing keys and operator tokens

**Files:**
- Create: `internal/hoglaketoken/token.go`
- Test: `internal/hoglaketoken/token_test.go`, which reads `../../third_party/hoglake/contract-vectors.json`

**Interfaces:**
- Produces, in package `hoglaketoken`:
  - `type SigningKey struct` (unexported fields)
  - `func GenerateKey() (*SigningKey, error)`
  - `func DecodeKey(value string) (*SigningKey, error)`. It accepts hoglake's key format; `kid` is optional and derived when absent.
  - `func (k *SigningKey) Encode() string`
  - `func (k *SigningKey) KeyID() string`
  - `func (k *SigningKey) Sign(claims map[string]any) (string, error)`
  - `func (k *SigningKey) Verify(token string) (map[string]any, error)`, used by tests in later tasks.
  - `func CatalogOperatorClaims(catalog string, now time.Time, jti string) map[string]any`

- [ ] **Step 1: Write the failing tests.**
  - `TestKeyIDMatchesVectors`. Build the key with `DecodeKey(base64url(JSON{kty:"EC",crv:"P-256",d:vectors.test_private_key_d,x:jwks.keys[0].x,y:jwks.keys[0].y}))`, then assert `KeyID() == "cc10b5ab649c34a4"`.
  - `TestSignMatchesOperatorProvisioner`. Sign the claims of the `operator_provisioner` vector. Assert:
    - the decoded header equals the vector's `header`;
    - the decoded claims equal the vector's `claims` (compared as maps after a JSON round trip);
    - the signature verifies with the vector's JWKS public key under ES256.
  - `TestEncodeDecodeRoundTrip`. A generated key survives `Encode` and then `DecodeKey` with the same `KeyID`. `Encode()` has no `=`, and decodes to JSON with exactly the keys `kty`, `crv`, `kid`, `d`, `x` and `y`, where `kty == "EC"` and `crv == "P-256"`.
  - `TestCatalogOperatorClaims`. With `now = time.Unix(1767225600, 0)` and `jti = "00000000-0000-4000-8000-000000000001"`, the result equals: `{"iss":"hoglake","aud":["hoglake","hoglite"],"sub":"hoglake-operator","jti":jti,"ten":"operator","org":"local","cat":{"demo":["admin"]},"cli":"hoglake-operator","iat":1767225600,"nbf":1767225600,"exp":1767225900}`.
- [ ] **Step 2: Run them and check they fail.** Run `go test ./internal/hoglaketoken/`. Expected: a compile failure.
- [ ] **Step 3: Implement** with `github.com/go-jose/go-jose/v4`:
  - ES256 signatures are 64-byte `r||s`.
  - `KeyID` takes `jose.JSONWebKey.Thumbprint(crypto.SHA256)`, first 8 bytes, as hex.
  - Coordinates are 32 bytes each, base64url-encoded.
- [ ] **Step 4: Run the tests and check they pass.** Run `go test ./internal/hoglaketoken/`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/hoglaketoken go.mod go.sum && git commit -m "feat: hoglake local signing key and operator tokens"`

### Task 5: Rendering the cluster's child objects

**Files:**
- Create: `internal/render/render.go`
- Test: `internal/render/render_test.go`

**Interfaces:**
- Consumes: the `api/v1alpha1` types from Task 2.
- Produces, in package `render`:
  - **Names:** `ServerName(c) string` (`<name>-api`), `WebuiName(c) string`, `SigningKeySecretName(c) string`, and `ServerURL(c) string` (`http://<name>-api.<ns>.svc.cluster.local:8080`).
  - **Objects:** `ServerDeployment(c *v1alpha1.HoglakeCluster, secretHash string) *appsv1.Deployment`, `ServerService(c) *corev1.Service`, `WebuiDeployment(c) *appsv1.Deployment`, `WebuiService(c) *corev1.Service`, and `SigningKeySecret(c, encodedKey string) *corev1.Secret`.
  - **Hash:** `SecretHash(secrets ...*corev1.Secret) string`.
  - **Labels:** `app.kubernetes.io/name=hoglake`, `app.kubernetes.io/instance=<name>`, `app.kubernetes.io/component=api|webui`, and `app.kubernetes.io/managed-by=hoglake-operator`.
  - **Pod annotation:** `hoglake.tomburdge.github.io/secret-hash`.
  - Owner references are set by the controller, not here.

- [ ] **Step 1: Write the failing tests.**
  - `TestServerEnvDisabled`. The env, in order, is:
    - `HOGLAKE_INSTANCE_NAME=lake` and `HOGLAKE_JDBC_URL=<spec>`
    - `HOGLAKE_DB_USER` and `HOGLAKE_DB_PASSWORD`, each a secretKeyRef to `pg-creds` (`username` and `password`)
    - `HOGLAKE_S3_ENDPOINT`, `HOGLAKE_S3_REGION` and `HOGLAKE_S3_PATH_STYLE=true`
    - `HOGLAKE_S3_ACCESS_KEY` and `HOGLAKE_S3_SECRET_KEY`, each a secretKeyRef to `s3-creds` (`accessKey` and `secretKey`)
    - `HOGLAKE_AUTH_MODE=off`
    - then the user's `env` entries, unchanged.
  - `TestServerEnvOmitsUnset`. With no endpoint, region, pathStyle or S3 Secret, none of those five S3 variables is present.
  - `TestServerEnvLocal`. `HOGLAKE_AUTH_MODE=local`, and `HOGLAKE_AUTH_SIGNING_KEY` is a secretKeyRef to `lake-signing-key` / `signingKey`.
  - `TestServerDeploymentShape`. Checks the image, replicas (default 1), the container port `http` 8080, the liveness `/livez` and readiness `/healthz` HTTP probes on `http`, `maxUnavailable` 0, `runAsNonRoot` true, `serviceAccountName` passed through, and the hash annotation equal to the argument.
  - `TestWebui`. `HOGLAKE_API=http://lake-api.default.svc.cluster.local:8080`, the webui image, and a probe on `/health` port 8080.
  - `TestServices`. Each Service selects its own component's labels on port 8080.
  - `TestSecretHash`. The hash is stable whatever order the Secrets are passed in, and changes when one byte of data changes.
- [ ] **Step 2: Run them and check they fail.** Run `go test ./internal/render/`. Expected: a compile failure.
- [ ] **Step 3: Implement.** `SecretHash` is sha256 over the namespace/name of each Secret, sorted, followed by its data keys in sorted order with their values, then truncated to 16 hex characters.
- [ ] **Step 4: Run the tests and check they pass.** Run `go test ./internal/render/`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/render && git commit -m "feat: render hoglake server and webui objects"`

### Task 6: HoglakeCluster controller

**Files:**
- Modify: `internal/controller/hoglakecluster_controller.go`, `cmd/main.go`
- Test: `internal/controller/hoglakecluster_controller_test.go`

**Interfaces:**
- Consumes: `render.*` (Task 5), `hoglaketoken.GenerateKey` and `DecodeKey` (Task 4), and `hoglakeapi.NewClientWithResponses` (Task 3).
- Produces: `HoglakeClusterReconciler{Client client.Client; Scheme *runtime.Scheme; ServerURL func(*v1alpha1.HoglakeCluster) string; HTTPClient *http.Client}`.
  - In `main.go`, `ServerURL` defaults to `render.ServerURL`, and `HTTPClient` to a client with a 10s timeout.
  - Field index `.spec.secretRefs` lists the Postgres and S3 Secret names, for the Secret watch.
  - The cluster counts as Ready when the `<name>-api` Deployment has condition `Available=True` (and the webui's too, when enabled). The catalog controller (Task 7) reads that.

- [ ] **Step 1: Write the failing envtest specs.** Hoglake's `/v1/info` is faked with an `httptest` server answering `{"version":"9.9.9"}`, and `ServerURL` returns its URL. envtest has no kubelet, so specs that need readiness set the Deployment's status by hand.
  1. **Children are created.** `<name>-api` and `<name>-webui` Deployments and Services exist, each with a controller owner reference to the cluster.
  2. **Signing key under `Local`.** `lake-signing-key` is created, and `DecodeKey` accepts its `signingKey`. A second reconcile leaves the value unchanged.
  3. **Missing Secret** (Review Focus 1). With `pg-creds` absent, `Ready=False`, reason `SecretNotFound`, and the message contains `pg-creds`. After `pg-creds` is created, the server Deployment exists.
  4. **Secret change rolls pods.** Changing `pg-creds` data changes the pod template annotation `hoglake.tomburdge.github.io/secret-hash`.
  5. **Webui disabled.** Setting `webui.enabled=false` deletes the webui Deployment and Service.
  6. **Switching to `Local`** (Review Focus 4). Going from `Disabled` to `Local` creates the Secret, changes the hash annotation, and sets the env to `HOGLAKE_AUTH_MODE=local`.
  7. **Ready and version.** After the Deployments get `Available=True`: `Ready=True`, `status.version == "9.9.9"`, `status.endpoint == render.ServerURL(c)` and `observedGeneration == generation`.
  8. **Version call failing.** When the info server answers 500, `Ready` is still True and `version` keeps its previous value.
  9. **Console condition.** Under `Local` with the webui enabled, `ConsoleUsable=False`, reason `AuthWithoutLoginService`. Under `Disabled`, `ConsoleUsable=True`.
  10. **Drift is reverted.** Editing the `<name>-api` Deployment's image by hand is undone on the next reconcile.
- [ ] **Step 2: Run them and check they fail.** Run `make test`. Expected: the cluster specs fail.
- [ ] **Step 3: Implement `Reconcile`.**
  - Get the cluster. Under `Local`, create the signing-key Secret if it's missing; never update it.
  - Read the referenced Secrets, plus the signing key under `Local`. If one is missing, set `Ready=False` / `SecretNotFound` and return without error. The Secret watch brings the reconcile back.
  - `controllerutil.CreateOrUpdate` each child from `render.*`, with `SetControllerReference`. Delete the webui objects when the webui is disabled.
  - Compute the status, and call `getInstanceInfo` only when Ready.
  - `SetupWithManager`: `Owns(&appsv1.Deployment{})`, `Owns(&corev1.Service{})`, `Owns(&corev1.Secret{})`, and `Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(...))` through the index.
  - RBAC markers for Deployments, Services, Secrets and Events.
- [ ] **Step 4: Run the tests and check they pass.** Run `make manifests generate test`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add -A && git commit -m "feat: HoglakeCluster controller"`

### Task 7: HoglakeCatalog controller

**Files:**
- Create: `internal/hoglake/client.go`, `internal/controller/fakehoglake_test.go`
- Modify: `internal/controller/hoglakecatalog_controller.go`, `cmd/main.go`
- Test: `internal/controller/hoglakecatalog_controller_test.go`

**Interfaces:**
- Consumes: Tasks 2 to 6. The cluster is Ready when its `Ready` condition is True.
- Produces:
  - `hoglake.NewClient(baseURL string, httpClient *http.Client, key *hoglaketoken.SigningKey, catalog string, now func() time.Time) (*hoglakeapi.ClientWithResponses, error)`.
    - `baseURL` is the server URL without `/v1`; `NewClient` appends it.
    - A nil `key` sends no `Authorization` header.
    - Otherwise every request carries `Bearer <Sign(CatalogOperatorClaims(catalog, now(), uuid))>`.
  - `HoglakeCatalogReconciler{Client; Scheme; ServerURL func(*v1alpha1.HoglakeCluster) string; HTTPClient *http.Client; Now func() time.Time; Resync time.Duration}`. In `main.go`, `Resync` is 5 minutes.
  - Field index `.catalogKey`, with the value `<clusterRef.name>/<CatalogName()>`.
  - Ready condition reasons:
    - `Synced` (True)
    - `ClusterNotFound`, `ClusterNotReady`, `Conflict`, `DataPathMismatch`
    - `BackendUnavailable` (503 or a network error)
    - `Refused`: any other 4xx, with the message `<hoglake error code>: <detail>`

- [ ] **Step 1: Write the fake.** `fakehoglake_test.go` is an `httptest` handler holding catalogs in memory.
  - It serves `GET`/`POST` on `/v1/catalogs` and `/v1/catalogs/{c}`, `GET`/`PATCH` on `/v1/catalogs/{c}/options` and `GET /v1/info`.
  - It records every request: method, path, `Authorization` header and body.
  - It can be told to answer 503, 422 (`{"error":"validation","detail":"overlap"}`), or 503 with `{"error":"commit_outcome_unknown"}` after storing the catalog.
  - It fails the test on any `DELETE`.
  - New catalogs start with `snapshot_retention_seconds: null` and `consumer_floor: false`.
- [ ] **Step 2: Write the failing envtest specs.** A Ready cluster is simulated by setting its status condition by hand.
  1. **Create.** One `POST`, whose body is `name=demo`, `data_path`, `author=hoglake-operator` and `message=HoglakeCatalog default/demo`. Then `Ready=True` / `Synced`, `status.catalogName=demo`, and a result with `RequeueAfter == 5*time.Minute`.
  2. **Adopt.** A pre-existing catalog with the same `data_path` gets no `POST`, and `Synced`.
  3. **Different `data_path`.** It ends in `DataPathMismatch`, with no `PATCH`.
  4. **Option sync.**
     - With `snapshotRetentionSeconds: 86400` and `consumerFloor: true`, one `PATCH` carries exactly those two fields plus author and message.
     - With neither field set, there's no `PATCH`.
     - When the values already match, there's no `PATCH`.
  5. **Refused.** A 422 on create gives `Refused`, with a message containing `validation`.
  6. **Unavailable.** A 503 gives `BackendUnavailable`, and the result requeues.
  7. **Unknown outcome.** On `commit_outcome_unknown`, the next request is a `GET`, not a second `POST`. It ends `Synced`, with exactly 1 `POST` recorded.
  8. **Cluster not Ready** (Review Focus 2). `ClusterNotReady`, with zero requests recorded. Once the cluster turns Ready, it reaches `Synced`.
  9. **Cluster deleted** (Review Focus 3). `ClusterNotFound`. Deleting the catalog object removes it from the API server, and no requests are recorded.
  10. **Two objects, one catalog** (Review Focus 5). Object `demo` exists first, then object `other` arrives with `spec.name: demo`. `demo` is `Synced` and `other` is `Conflict`. Deleting `demo` turns `other` `Synced`.
  11. **Tokens under `Local`** (Review Focus 4). Every recorded request has `Bearer`, and `Verify`, using the key from `lake-signing-key`, returns `cat == {"demo":["admin"]}` and `exp-iat == 300`. Under `Disabled`, no request has an `Authorization` header.
- [ ] **Step 3: Run them and check they fail.** Run `make test`. Expected: the catalog specs fail.
- [ ] **Step 4: Implement.**
  - Follow the spec's six reconcile steps, in order. Whichever object was created first owns a contested catalog; ties break by name.
  - No finalizer, and no owner reference to the cluster, so catalogs are never garbage-collected with their cluster.
  - `SetupWithManager` watches `HoglakeCluster`s and maps each to the catalogs whose `clusterRef` names it, through a second index `.spec.clusterRef.name`.
  - It also watches `HoglakeCatalog` deletes, to re-queue the others with the same `.catalogKey`.
- [ ] **Step 5: Run the tests and check they pass.** Run `make manifests generate test`. Expected: PASS.
- [ ] **Step 6: Commit.** `git add -A && git commit -m "feat: HoglakeCatalog controller"`

### Task 8: End-to-end test on kind

**Files:**
- Create in `test/e2e/fixtures/`:
  - `postgres.yaml`: Deployment, Service and Secret `pg-creds` (`postgres:18`, db, user and password all `hoglake`)
  - `s3.yaml`: the silo Deployment, Service and Secret `s3-creds`, using `docker.io/pgsty/silo:RELEASE.2026-09-16T00-00-00Z@sha256:635197cb9f36d01bee221d34d1c7d7960f6a95c48b0b6c01d99cd13bdae51a46`
  - `s3-bucket.yaml`: a Job that runs `mc mb` for bucket `hoglake`
  - `cluster.yaml`, `catalog.yaml`
- Modify: `test/e2e/e2e_test.go`

- [ ] **Step 1: Write the e2e specs** in namespace `hoglake-e2e`, using the pinned images and `http://lake-api.hoglake-e2e.svc.cluster.local:8080`.
  1. **Disabled.** Apply the fixtures and wait for the bucket Job, then apply `cluster.yaml` (`Disabled`). Wait for `Ready=True`, with `status.version` non-empty.
  2. **Catalog.** Apply `catalog.yaml` and wait for `Synced`. A `curlimages/curl` pod gets `GET /v1/catalogs/demo`, answering 200 with `data_path` `s3://hoglake/demo/`.
  3. **Delete and adopt.** Delete the catalog object. The same `GET` still answers 200. Re-applying the object reaches `Synced` again.
  4. **Local.** Patch the cluster to `Local` and wait for the rollout and `Ready`.
     - Get a token with `kubectl exec deploy/lake-api -n hoglake-e2e -- /app/bin/hoglake-server token mint --operator`.
     - `GET /v1/catalogs/demo` without a token answers 401, and with it answers 200.
     - Applying a second catalog `demo2` reaches `Synced`.
- [ ] **Step 2: Run them and check they fail.** Run `make test-e2e`. Expected: the new specs fail, while the scaffold's own specs pass.
- [ ] **Step 3: Implement** the fixtures and any helpers the specs need. No operator code should change. If a spec fails because of operator behaviour, fix that in the owning task's files and add an envtest spec that reproduces it.
- [ ] **Step 4: Run the tests and check they pass.** Run `make test-e2e`, then `make cleanup-test-e2e`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add test/e2e && git commit -m "test: kind end-to-end for cluster and catalog"`

### Task 9: CI and release workflow

**Files:**
- Create: `.github/workflows/release.yml`
- Modify: `Makefile`, setting `IMG ?= ghcr.io/tomburdge/hoglake-operator:dev`

- [ ] **Step 1: Write `release.yml`.**
  - **Trigger:** `on: push: tags: ['v*']`.
  - **Permissions:** `contents: write` and `packages: write`.
  - **Steps:**
    1. checkout and setup-go;
    2. `docker/setup-qemu-action` and `setup-buildx-action`;
    3. `docker/login-action` to `ghcr.io` with `GITHUB_TOKEN`;
    4. `docker/build-push-action` with `platforms: linux/amd64,linux/arm64`, tag `ghcr.io/tomburdge/hoglake-operator:${{ github.ref_name }}`, and the label `org.opencontainers.image.source=https://github.com/TomBurdge/hoglake-operator`;
    5. `make build-installer IMG=ghcr.io/tomburdge/hoglake-operator:${{ github.ref_name }}`;
    6. `gh release create ${{ github.ref_name }} dist/install.yaml --generate-notes`.
  - Keep the scaffolded `lint.yml`, `test.yml` and `test-e2e.yml` as they are.
- [ ] **Step 2: Check the workflows.** Run `go run github.com/rhysd/actionlint/cmd/actionlint@latest`. Expected: no output, exit 0.
- [ ] **Step 3: Check the installer.**
  - Run `make build-installer IMG=ghcr.io/tomburdge/hoglake-operator:v0.0.0-check && grep -c 'image: ghcr.io/tomburdge/hoglake-operator:v0.0.0-check' dist/install.yaml`. Expected: `1`.
  - Run `docker build -t hoglake-operator:check .`. Expected: success.
  - Don't commit `dist/`.
- [ ] **Step 4: Commit.** `git add .github Makefile && git commit -m "ci: release operator image and install.yaml on tags"`
- [ ] **Step 5 (owner, outward-facing):**
  1. Create the public repository `TomBurdge/hoglake-operator`, push `main` and `v0`, and merge `v0` through a PR.
  2. Tag `v0.1.0` and push the tag.
  3. Check that the release has `install.yaml`, and that an anonymous `docker pull ghcr.io/tomburdge/hoglake-operator:v0.1.0` works. If the pull answers 401, make the package public in GitHub's package settings.

### Task 10: README and closing out

**Files:**
- Create or replace: `README.md`

- [ ] **Step 1: Write the README** with these sections:
  - **What this is.** Say plainly that it's unofficial and not affiliated with PostHog.
  - **Install:** `kubectl apply -f https://github.com/TomBurdge/hoglake-operator/releases/download/<tag>/install.yaml`.
  - **Quickstart.** Use the Task 8 fixtures, marked as development only. For production, point to CloudNativePG and real S3.
  - **Reference.** Document both kinds field by field. The examples are the `config/samples` files.
  - **Auth.**
    - `Disabled` and `Local`, and why the spelling isn't `off`.
    - Minting client tokens with `kubectl exec … token mint`.
    - The security note: reading `<name>-signing-key` or being able to `exec` into the server pod is effectively admin.
  - **Limitations.**
    - The console can't list catalogs under `Local`.
    - Every replica runs the maintenance loops.
    - Hoglake migrations are one-way, so rolling back the image isn't supported.
    - v0 can't drop catalogs, and can't set retention back to unlimited.
  - **Tested hoglake images.** The pinned pair, and the note that GHCR images stopped at 2026-11-30.
- [ ] **Step 2: Verify.** Run `make test && make lint`. Expected: PASS. Check that every command in the README matches a target or file that exists.
- [ ] **Step 3: Commit and close.**
  - Run `git add README.md && git commit -m "docs: README for v0"`.
  - Close the implementation kata issue with `--done --commit <sha> --message "<what shipped and how it was verified>"`, or `--pr <url>` once the owner has opened the PR.
