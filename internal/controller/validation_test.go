/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const (
	pinnedServerImage = "ghcr.io/posthog/hoglake-server:d510e91bddd2d9400718db6f5da76225093e153d"
	pinnedWebuiImage  = "ghcr.io/posthog/hoglake-webui:d510e91bddd2d9400718db6f5da76225093e153d"
)

var baseClusterYAML = `
apiVersion: hoglake.tomburdge.github.io/v1alpha1
kind: HoglakeCluster
metadata: {namespace: default}
spec:
  image: ` + pinnedServerImage + `
  postgres:
    jdbcURL: jdbc:postgresql://pg:5432/hoglake
    credentialsSecretRef: {name: pg-creds}
  s3: {}
  webui:
    image: ` + pinnedWebuiImage + `
`

var baseCatalogYAML = `
apiVersion: hoglake.tomburdge.github.io/v1alpha1
kind: HoglakeCatalog
metadata: {namespace: default}
spec:
  clusterRef: {name: lake}
  dataPath: s3://hoglake/demo/
`

var objectSeq atomic.Int64

// decodeMerged decodes base, then overlays patch with JSON merge-patch rules
// (a null deletes). Both are YAML, decoded with sigs.k8s.io/yaml, so `off` is a boolean.
func decodeMerged(base, patch string) *unstructured.Unstructured {
	obj := map[string]any{}
	Expect(yaml.Unmarshal([]byte(base), &obj)).To(Succeed())
	overlay := map[string]any{}
	Expect(yaml.Unmarshal([]byte(patch), &overlay)).To(Succeed())
	mergeInto(obj, overlay)
	u := &unstructured.Unstructured{Object: obj}
	if u.GetName() == "" {
		u.SetName(fmt.Sprintf("validation-%d", objectSeq.Add(1)))
	}
	return u
}

func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
			continue
		}
		sm, srcIsMap := v.(map[string]any)
		dm, dstIsMap := dst[k].(map[string]any)
		if srcIsMap && dstIsMap {
			mergeInto(dm, sm)
			continue
		}
		dst[k] = v
	}
}

func expectOutcome(err error, wantErr string) {
	if wantErr == "" {
		Expect(err).NotTo(HaveOccurred())
		return
	}
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).To(ContainSubstring(wantErr))
}

func createForTest(u *unstructured.Unstructured) error {
	err := k8sClient.Create(ctx, u)
	if err == nil {
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, u)).To(Succeed()) })
	}
	return err
}

var _ = Describe("Validation", func() {
	DescribeTable("creating a HoglakeCluster",
		func(patch, wantErr string) {
			expectOutcome(createForTest(decodeMerged(baseClusterYAML, patch)), wantErr)
		},
		Entry("valid cluster with pinned server and webui images", `{}`, ""),
		Entry("untagged image", `spec: {image: ghcr.io/posthog/hoglake-server}`, "untagged"),
		Entry(":latest image", `spec: {image: "ghcr.io/posthog/hoglake-server:latest"}`, "latest"),
		Entry("registry port but no tag", `spec: {image: "localhost:5000/hoglake-server"}`, "untagged"),
		Entry("registry port and a tag", `spec: {image: "localhost:5000/hoglake-server:abc"}`, ""),
		Entry("digest", `spec: {image: "ghcr.io/posthog/hoglake-server@sha256:`+strings.Repeat("ab", 32)+`"}`, ""),
		Entry("untagged webui image", `spec: {webui: {image: ghcr.io/posthog/hoglake-webui}}`, "untagged"),
		Entry("no webui block", `spec: {webui: null}`, "webui.image is required unless webui.enabled is false"),
		Entry("webui disabled without an image", `spec: {webui: {enabled: false, image: null}}`, ""),
		Entry("auth.mode: off (a YAML boolean)", `spec: {auth: {mode: off}}`, "must be of type string"),
		Entry("auth.mode: Local", `spec: {auth: {mode: Local}}`, ""),
		Entry("env HOGLAKE_S3_REGION", `spec: {env: [{name: HOGLAKE_S3_REGION, value: x}]}`, "operator-owned"),
		Entry("env HOGLAKE_AUTH_ISSUER", `spec: {env: [{name: HOGLAKE_AUTH_ISSUER, value: x}]}`, "operator-owned"),
		Entry("name with a dot", `metadata: {name: my.lake}`, "metadata.name"),
		Entry("name starting with a digit", `metadata: {name: 1lake}`, "metadata.name"),
		Entry("name of 58 characters", `metadata: {name: `+strings.Repeat("a", 58)+`}`, "metadata.name"),
		Entry("name of 57 characters", `metadata: {name: `+strings.Repeat("a", 57)+`}`, ""),
		Entry("env HOGLAKE_COMPACTION_INTERVAL_MS", `spec: {env: [{name: HOGLAKE_COMPACTION_INTERVAL_MS, value: "1000"}]}`, ""),
	)

	DescribeTable("creating a HoglakeCatalog",
		func(patch, wantErr string) {
			expectOutcome(createForTest(decodeMerged(baseCatalogYAML, patch)), wantErr)
		},
		Entry("named demo, no spec.name", `metadata: {name: demo}`, ""),
		Entry("named my.lake, no spec.name", `metadata: {name: my.lake}`, "spec.name"),
		Entry("named my-lake with spec.name my_lake", `{metadata: {name: my-lake}, spec: {name: my_lake}}`, ""),
		Entry("spec.name Bad", `spec: {name: Bad}`, "should match"),
	)

	DescribeTable("updating a HoglakeCatalog",
		func(patch, wantErr string) {
			u := decodeMerged(baseCatalogYAML, `{}`)
			Expect(createForTest(u)).To(Succeed())
			overlay := map[string]any{}
			Expect(yaml.Unmarshal([]byte(patch), &overlay)).To(Succeed())
			// The catalog controller writes status too, so retry an update that conflicts with it.
			var updateErr error
			Eventually(func() error {
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(u), u)).To(Succeed())
				mergeInto(u.Object, overlay)
				updateErr = k8sClient.Update(ctx, u)
				if apierrors.IsConflict(updateErr) {
					return updateErr
				}
				return nil
			}).Should(Succeed())
			expectOutcome(updateErr, wantErr)
		},
		Entry("dataPath", `spec: {dataPath: "s3://hoglake/other/"}`, "immutable"),
		Entry("clusterRef.name", `spec: {clusterRef: {name: other}}`, "immutable"),
		Entry("adding spec.name", `spec: {name: added}`, "immutable"),
		Entry("snapshotRetentionSeconds", `spec: {snapshotRetentionSeconds: 3600}`, ""),
	)
})

var _ = Describe("Samples", func() {
	It("are accepted by the API server", func() {
		files, err := filepath.Glob(filepath.Join("..", "..", "config", "samples", "hoglake_v1alpha1_*.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(HaveLen(2))
		for _, f := range files {
			data, err := os.ReadFile(f)
			Expect(err).NotTo(HaveOccurred())
			u := &unstructured.Unstructured{}
			Expect(yaml.Unmarshal(data, &u.Object)).To(Succeed())
			Expect(createForTest(u)).To(Succeed(), f)
		}
	})
})
