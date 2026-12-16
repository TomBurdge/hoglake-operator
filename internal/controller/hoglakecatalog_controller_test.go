/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hoglakev1alpha1 "github.com/TomBurdge/hoglake-operator/api/v1alpha1"
	"github.com/TomBurdge/hoglake-operator/internal/hoglaketoken"
)

const (
	demo     = "demo"
	demoPath = "s3://hoglake/demo/"
)

func testCatalog(ns, name string, mutate ...func(*hoglakev1alpha1.HoglakeCatalog)) *hoglakev1alpha1.HoglakeCatalog {
	c := &hoglakev1alpha1.HoglakeCatalog{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: hoglakev1alpha1.HoglakeCatalogSpec{
			ClusterRef: corev1.LocalObjectReference{Name: "lake"},
			DataPath:   demoPath,
		},
	}
	for _, m := range mutate {
		m(c)
	}
	return c
}

func createCatalog(ns, name string, mutate ...func(*hoglakev1alpha1.HoglakeCatalog)) {
	Expect(k8sClient.Create(ctx, testCatalog(ns, name, mutate...))).To(Succeed())
}

func catalogReady(ns, name string) func() *metav1.Condition {
	return func() *metav1.Condition {
		c := &hoglakev1alpha1.HoglakeCatalog{}
		if err := k8sClient.Get(ctx, key(ns, name), c); err != nil {
			return nil
		}
		return meta.FindStatusCondition(c.Status.Conditions, hoglakev1alpha1.ConditionReady)
	}
}

func reconcileCatalog(ns, name string) (reconcile.Result, error) {
	return newCatalogReconciler(mgrClient).Reconcile(ctx, reconcile.Request{NamespacedName: key(ns, name)})
}

func synced() OmegaMatcher { return haveCondition(metav1.ConditionTrue, "Synced") }

var _ = Describe("HoglakeCatalog controller", func() {
	var ns string
	var fake *fakeHoglake
	BeforeEach(func() {
		ns = newNamespace("catalog")
		fake = fakes.For(ns)
	})

	It("creates the catalog with attribution and re-syncs every 5 minutes", func() {
		readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(synced())

		Expect(fake.Count("POST", "")).To(Equal(1))
		for _, r := range fake.Requests() {
			if r.Method == "POST" {
				Expect(r.Path).To(Equal("/v1/catalogs"))
				Expect(r.Body).To(Equal(map[string]any{
					"name": demo, "data_path": demoPath,
					"author": "hoglake-operator", "message": "HoglakeCatalog " + ns + "/demo",
				}))
			}
		}
		got := &hoglakev1alpha1.HoglakeCatalog{}
		Expect(k8sClient.Get(ctx, key(ns, demo), got)).To(Succeed())
		Expect(got.Status.CatalogName).To(Equal(demo))
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))

		Eventually(func(g Gomega) {
			res, err := reconcileCatalog(ns, demo)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(res.RequeueAfter).To(Equal(5 * time.Minute))
		}).Should(Succeed())
		Expect(fake.Count("POST", "")).To(Equal(1))
	})

	It("adopts an existing catalog with the same data_path", func() {
		fake.Seed(demo, fakeCatalog{DataPath: demoPath})
		readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(synced())
		Expect(fake.Count("POST", "")).To(BeZero())
	})

	It("refuses a catalog whose data_path differs", func() {
		fake.Seed(demo, fakeCatalog{DataPath: "s3://hoglake/elsewhere/"})
		readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo, func(c *hoglakev1alpha1.HoglakeCatalog) { c.Spec.SnapshotRetentionSeconds = new(int64(60)) })
		Eventually(catalogReady(ns, demo)).Should(haveCondition(metav1.ConditionFalse, "DataPathMismatch"))
		Expect(fake.Count("POST", "")).To(BeZero())
		Expect(fake.Count("PATCH", "")).To(BeZero())
	})

	Describe("option sync", func() {
		It("patches exactly the fields set in the spec", func() {
			readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
			createCatalog(ns, demo, func(c *hoglakev1alpha1.HoglakeCatalog) {
				c.Spec.SnapshotRetentionSeconds = new(int64(86400))
				c.Spec.ConsumerFloor = new(true)
			})
			Eventually(catalogReady(ns, demo)).Should(synced())
			Expect(fake.Count("PATCH", "/v1/catalogs/demo/options")).To(Equal(1))
			for _, r := range fake.Requests() {
				if r.Method == "PATCH" {
					Expect(r.Body).To(Equal(map[string]any{
						"snapshot_retention_seconds": float64(86400), "consumer_floor": true,
						"author": "hoglake-operator", "message": "HoglakeCatalog " + ns + "/demo",
					}))
				}
			}
		})

		It("never sends a retention it was not given (null means unlimited)", func() {
			fake.Seed(demo, fakeCatalog{DataPath: demoPath, Retention: new(int64(3600))})
			readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
			createCatalog(ns, demo, func(c *hoglakev1alpha1.HoglakeCatalog) { c.Spec.ConsumerFloor = new(true) })
			Eventually(catalogReady(ns, demo)).Should(synced())
			Expect(fake.Count("PATCH", "")).To(Equal(1))
			for _, r := range fake.Requests() {
				if r.Method == "PATCH" {
					Expect(r.Body).NotTo(HaveKey("snapshot_retention_seconds"))
					Expect(r.Body).To(HaveKeyWithValue("consumer_floor", true))
				}
			}
		})

		It("does not patch when the spec sets no options", func() {
			readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
			createCatalog(ns, demo)
			Eventually(catalogReady(ns, demo)).Should(synced())
			Expect(fake.Count("PATCH", "")).To(BeZero())
		})

		It("does not patch when the options already match", func() {
			fake.Seed(demo, fakeCatalog{DataPath: demoPath, Retention: new(int64(86400)), Floor: true})
			readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
			createCatalog(ns, demo, func(c *hoglakev1alpha1.HoglakeCatalog) {
				c.Spec.SnapshotRetentionSeconds = new(int64(86400))
				c.Spec.ConsumerFloor = new(true)
			})
			Eventually(catalogReady(ns, demo)).Should(synced())
			Expect(fake.Count("PATCH", "")).To(BeZero())
		})
	})

	It("reports hoglake's refusal", func() {
		fake.FailCreate(createOverlap)
		readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(And(haveCondition(metav1.ConditionFalse, "Refused"),
			HaveField("Message", ContainSubstring("validation"))))
	})

	It("reports an unavailable backend and retries", func() {
		fake.FailCreate(createUnavailable)
		readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(haveCondition(metav1.ConditionFalse, "BackendUnavailable"))
		Eventually(func() error {
			res, err := reconcileCatalog(ns, demo)
			if err == nil && res.RequeueAfter > 0 {
				return nil
			}
			return err
		}).Should(MatchError(ContainSubstring("503")))
	})

	It("re-reads instead of re-creating after commit_outcome_unknown", func() {
		fake.FailCreate(createOutcomeUnknown)
		readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(synced())
		reqs := fake.Requests()
		Expect(fake.Count("POST", "")).To(Equal(1))
		for i, r := range reqs {
			if r.Method == "POST" {
				Expect(len(reqs)).To(BeNumerically(">", i+1))
				Expect(reqs[i+1].Method).To(Equal("GET"))
				Expect(reqs[i+1].Path).To(Equal("/v1/catalogs/demo"))
			}
		}
	})

	It("waits for its cluster to be Ready without calling hoglake", func() {
		createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(haveCondition(metav1.ConditionFalse, "ClusterNotReady"))
		Consistently(fake.Requests, time.Second).Should(BeEmpty())

		Eventually(fetch(&corev1.Service{}, ns, "lake-webui")).Should(Succeed())
		markAvailable(ns, "lake-api")
		markAvailable(ns, "lake-webui")
		Eventually(catalogReady(ns, demo)).Should(synced())
	})

	It("reports a deleted cluster, and its deletion needs nothing from hoglake", func() {
		c := readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(synced())

		Expect(k8sClient.Delete(ctx, c)).To(Succeed())
		Eventually(catalogReady(ns, demo)).Should(haveCondition(metav1.ConditionFalse, "ClusterNotFound"))
		before := len(fake.Requests())
		Expect(k8sClient.Delete(ctx, testCatalog(ns, demo))).To(Succeed())
		Eventually(notFound(&hoglakev1alpha1.HoglakeCatalog{}, ns, demo)).Should(BeTrue())
		Consistently(func() int { return len(fake.Requests()) }, time.Second).Should(Equal(before))
	})

	It("gives a contested catalog to the older object, then to the other when it goes", func() {
		readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		// The older object sorts after the newer one by name, so only its age can make it the owner.
		createCatalog(ns, "zeta", func(c *hoglakev1alpha1.HoglakeCatalog) { c.Spec.Name = demo })
		Eventually(catalogReady(ns, "zeta")).Should(synced())
		time.Sleep(1100 * time.Millisecond) // creationTimestamp has one-second resolution
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(haveCondition(metav1.ConditionFalse, "Conflict"))
		Consistently(catalogReady(ns, "zeta"), time.Second).Should(synced())

		Expect(k8sClient.Delete(ctx, testCatalog(ns, "zeta"))).To(Succeed())
		Eventually(catalogReady(ns, demo)).Should(synced())
		Expect(fake.Count("POST", "")).To(Equal(1))
	})

	It("starts signing requests when its live cluster switches to Local", func() {
		c := readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(ns, demo)
		Eventually(catalogReady(ns, demo)).Should(synced())
		before := len(fake.Requests())
		for _, r := range fake.Requests() {
			Expect(r.Authorization).To(BeEmpty(), r.Method+" "+r.Path)
		}

		updateWith(c, func(c *hoglakev1alpha1.HoglakeCluster) { c.Spec.Auth.Mode = hoglakev1alpha1.AuthModeLocal })
		Eventually(func() int { return len(fake.Requests()) }).Should(BeNumerically(">", before))
		Eventually(catalogReady(ns, demo)).Should(synced())

		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key(ns, "lake-signing-key"), s)).To(Succeed())
		signer, err := hoglaketoken.DecodeKey(string(s.Data["signingKey"]))
		Expect(err).NotTo(HaveOccurred())
		for _, r := range fake.Requests()[before:] {
			token, ok := strings.CutPrefix(r.Authorization, "Bearer ")
			Expect(ok).To(BeTrue(), r.Method+" "+r.Path)
			claims, err := signer.Verify(token)
			Expect(err).NotTo(HaveOccurred())
			Expect(claims["cat"]).To(Equal(map[string]any{demo: []any{"admin"}}))
		}
	})

	It("signs every request under Local, and sends no token under Disabled", func() {
		readyCluster(ns, hoglakev1alpha1.AuthModeLocal)
		createCatalog(ns, demo, func(c *hoglakev1alpha1.HoglakeCatalog) { c.Spec.ConsumerFloor = new(true) })
		Eventually(catalogReady(ns, demo)).Should(synced())

		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key(ns, "lake-signing-key"), s)).To(Succeed())
		signer, err := hoglaketoken.DecodeKey(string(s.Data["signingKey"]))
		Expect(err).NotTo(HaveOccurred())
		reqs := fake.Requests()
		Expect(reqs).NotTo(BeEmpty())
		for _, r := range reqs {
			token, ok := strings.CutPrefix(r.Authorization, "Bearer ")
			Expect(ok).To(BeTrue(), r.Method+" "+r.Path)
			claims, err := signer.Verify(token)
			Expect(err).NotTo(HaveOccurred())
			Expect(claims["cat"]).To(Equal(map[string]any{demo: []any{"admin"}}))
			Expect(claims["exp"].(float64) - claims["iat"].(float64)).To(Equal(300.0))
		}

		other := newNamespace("catalog")
		readyCluster(other, hoglakev1alpha1.AuthModeDisabled)
		createCatalog(other, demo)
		Eventually(catalogReady(other, demo)).Should(synced())
		for _, r := range fakes.For(other).Requests() {
			Expect(r.Authorization).To(BeEmpty(), r.Method+" "+r.Path)
		}
	})
})
