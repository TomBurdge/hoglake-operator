/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"fmt"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hoglakev1alpha1 "github.com/TomBurdge/hoglake-operator/api/v1alpha1"
	"github.com/TomBurdge/hoglake-operator/internal/hoglaketoken"
	"github.com/TomBurdge/hoglake-operator/internal/render"
)

var nsSeq int

// newNamespace gives each spec its own namespace (and so its own fake hoglake).
func newNamespace(prefix string) string {
	nsSeq++
	ns := fmt.Sprintf("%s-%d", prefix, nsSeq)
	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).To(Succeed())
	return ns
}

func createSecret(ns, name string, data map[string]string) {
	Expect(k8sClient.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, StringData: data})).To(Succeed())
}

func createPostgresSecret(ns string) {
	createSecret(ns, "pg-creds", map[string]string{"username": "hoglake", "password": "secret"})
}

func createS3Secret(ns string) {
	createSecret(ns, "s3-creds", map[string]string{"accessKey": "ak", "secretKey": "sk"})
}

func testCluster(ns string, mode hoglakev1alpha1.AuthMode) *hoglakev1alpha1.HoglakeCluster {
	return &hoglakev1alpha1.HoglakeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "lake", Namespace: ns},
		Spec: hoglakev1alpha1.HoglakeClusterSpec{
			Image: pinnedServerImage,
			Postgres: hoglakev1alpha1.PostgresSpec{
				JDBCURL:              "jdbc:postgresql://pg:5432/hoglake",
				CredentialsSecretRef: corev1.LocalObjectReference{Name: "pg-creds"},
			},
			S3: hoglakev1alpha1.S3Spec{
				Endpoint:             "http://s3:9000",
				CredentialsSecretRef: &corev1.LocalObjectReference{Name: "s3-creds"},
			},
			Auth:  hoglakev1alpha1.AuthSpec{Mode: mode},
			Webui: hoglakev1alpha1.WebuiSpec{Image: pinnedWebuiImage},
		},
	}
}

// createCluster creates both credential Secrets and a cluster named lake.
func createCluster(ns string, mode hoglakev1alpha1.AuthMode) *hoglakev1alpha1.HoglakeCluster {
	createPostgresSecret(ns)
	createS3Secret(ns)
	c := testCluster(ns, mode)
	Expect(k8sClient.Create(ctx, c)).To(Succeed())
	return c
}

func key(ns, name string) types.NamespacedName {
	return types.NamespacedName{Namespace: ns, Name: name}
}

// fetch returns a function for Eventually that gets obj by name.
func fetch(obj client.Object, ns, name string) func() error {
	return func() error { return k8sClient.Get(ctx, key(ns, name), obj) }
}

func notFound(obj client.Object, ns, name string) func() bool {
	return func() bool { return apierrors.IsNotFound(k8sClient.Get(ctx, key(ns, name), obj)) }
}

// updateWith re-reads obj and applies change until the update does not conflict.
func updateWith[T client.Object](obj T, change func(T)) {
	Eventually(func() error {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			return err
		}
		change(obj)
		return k8sClient.Update(ctx, obj)
	}).Should(Succeed())
}

// clusterCondition reads a condition of the cluster named lake.
func clusterCondition(ns, condType string) func() *metav1.Condition {
	return func() *metav1.Condition {
		c := &hoglakev1alpha1.HoglakeCluster{}
		if err := k8sClient.Get(ctx, key(ns, "lake"), c); err != nil {
			return nil
		}
		return meta.FindStatusCondition(c.Status.Conditions, condType)
	}
}

func haveCondition(status metav1.ConditionStatus, reason string) OmegaMatcher {
	return And(Not(BeNil()), HaveField("Status", status), HaveField("Reason", reason))
}

// markAvailable does the kubelet's and deployment controller's job: envtest has neither.
func markAvailable(ns, name string) {
	Eventually(func() error {
		d := &appsv1.Deployment{}
		if err := k8sClient.Get(ctx, key(ns, name), d); err != nil {
			return err
		}
		d.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}}
		return k8sClient.Status().Update(ctx, d)
	}).Should(Succeed())
}

func secretHashOf(ns string) func() string {
	return func() string {
		d := &appsv1.Deployment{}
		if err := k8sClient.Get(ctx, key(ns, "lake-api"), d); err != nil {
			return ""
		}
		return d.Spec.Template.Annotations[render.SecretHashAnnotation]
	}
}

func serverEnvValue(ns, name string) func() string {
	return func() string {
		d := &appsv1.Deployment{}
		if err := k8sClient.Get(ctx, key(ns, "lake-api"), d); err != nil {
			return ""
		}
		for _, e := range d.Spec.Template.Spec.Containers[0].Env {
			if e.Name == name {
				return e.Value
			}
		}
		return ""
	}
}

func readyCluster(ns string, mode hoglakev1alpha1.AuthMode) *hoglakev1alpha1.HoglakeCluster {
	c := createCluster(ns, mode)
	Eventually(fetch(&appsv1.Deployment{}, ns, "lake-webui")).Should(Succeed())
	markAvailable(ns, "lake-api")
	markAvailable(ns, "lake-webui")
	Eventually(clusterCondition(ns, hoglakev1alpha1.ConditionReady)).
		Should(haveCondition(metav1.ConditionTrue, "Available"))
	return c
}

var _ = Describe("HoglakeCluster controller", func() {
	var ns string
	BeforeEach(func() { ns = newNamespace("cluster") })

	It("creates the server and webui Deployments and Services, owned by the cluster", func() {
		c := createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		for _, obj := range []client.Object{
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "lake-api"}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "lake-api"}},
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "lake-webui"}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "lake-webui"}},
		} {
			Eventually(fetch(obj, ns, obj.GetName())).Should(Succeed())
			owner := metav1.GetControllerOf(obj)
			Expect(owner).NotTo(BeNil(), obj.GetName())
			Expect(owner.UID).To(Equal(c.UID), obj.GetName())
		}
	})

	It("creates a signing key under Local and never changes it", func() {
		createCluster(ns, hoglakev1alpha1.AuthModeLocal)
		s := &corev1.Secret{}
		Eventually(fetch(s, ns, "lake-signing-key")).Should(Succeed())
		value := string(s.Data["signingKey"])
		_, err := hoglaketoken.DecodeKey(value)
		Expect(err).NotTo(HaveOccurred())

		// The manager reconciles too, so a status write can conflict: retry until one reconcile completes.
		Eventually(func() error {
			_, err := newClusterReconciler(k8sClient).Reconcile(ctx, reconcile.Request{NamespacedName: key(ns, "lake")})
			return err
		}).Should(Succeed())
		Expect(k8sClient.Get(ctx, key(ns, "lake-signing-key"), s)).To(Succeed())
		Expect(string(s.Data["signingKey"])).To(Equal(value))
	})

	It("reports a missing Secret and recovers when it appears", func() {
		createS3Secret(ns)
		Expect(k8sClient.Create(ctx, testCluster(ns, hoglakev1alpha1.AuthModeDisabled))).To(Succeed())
		ready := clusterCondition(ns, hoglakev1alpha1.ConditionReady)
		Eventually(ready).Should(And(haveCondition(metav1.ConditionFalse, "SecretNotFound"),
			HaveField("Message", ContainSubstring("pg-creds"))))
		Expect(k8sClient.Get(ctx, key(ns, "lake-api"), &appsv1.Deployment{})).NotTo(Succeed())

		createPostgresSecret(ns)
		Eventually(fetch(&appsv1.Deployment{}, ns, "lake-api")).Should(Succeed())
	})

	It("reports a Secret that lacks a key", func() {
		createS3Secret(ns)
		createSecret(ns, "pg-creds", map[string]string{"username": "someone"})
		Expect(k8sClient.Create(ctx, testCluster(ns, hoglakev1alpha1.AuthModeDisabled))).To(Succeed())
		Eventually(clusterCondition(ns, hoglakev1alpha1.ConditionReady)).
			Should(And(haveCondition(metav1.ConditionFalse, "SecretNotFound"),
				HaveField("Message", And(ContainSubstring("pg-creds"), ContainSubstring("password")))))
	})

	It("rolls the server pods when a referenced Secret changes", func() {
		createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		Eventually(secretHashOf(ns)).ShouldNot(BeEmpty())
		before := secretHashOf(ns)()
		updateWith(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "pg-creds", Namespace: ns}}, func(s *corev1.Secret) {
			s.Data["password"] = []byte("rotated")
		})
		Eventually(secretHashOf(ns)).ShouldNot(Equal(before))
	})

	It("deletes the webui when it is disabled", func() {
		c := createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		Eventually(fetch(&corev1.Service{}, ns, "lake-webui")).Should(Succeed())
		updateWith(c, func(c *hoglakev1alpha1.HoglakeCluster) { c.Spec.Webui.Enabled = new(false) })
		Eventually(notFound(&appsv1.Deployment{}, ns, "lake-webui")).Should(BeTrue())
		Eventually(notFound(&corev1.Service{}, ns, "lake-webui")).Should(BeTrue())
	})

	It("switches a live cluster from Disabled to Local", func() {
		c := createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		Eventually(secretHashOf(ns)).ShouldNot(BeEmpty())
		before := secretHashOf(ns)()
		Expect(serverEnvValue(ns, "HOGLAKE_AUTH_MODE")()).To(Equal("off"))

		updateWith(c, func(c *hoglakev1alpha1.HoglakeCluster) { c.Spec.Auth.Mode = hoglakev1alpha1.AuthModeLocal })
		Eventually(fetch(&corev1.Secret{}, ns, "lake-signing-key")).Should(Succeed())
		Eventually(secretHashOf(ns)).ShouldNot(Equal(before))
		Eventually(serverEnvValue(ns, "HOGLAKE_AUTH_MODE")).Should(Equal("local"))
	})

	It("never reports the signing key missing while switching to Local", func() {
		c := createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		Eventually(clusterCondition(ns, hoglakev1alpha1.ConditionReady)).ShouldNot(BeNil())
		watcher, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		w, err := watcher.Watch(ctx, &hoglakev1alpha1.HoglakeClusterList{}, client.InNamespace(ns))
		Expect(err).NotTo(HaveOccurred())
		defer w.Stop()

		updateWith(c, func(c *hoglakev1alpha1.HoglakeCluster) { c.Spec.Auth.Mode = hoglakev1alpha1.AuthModeLocal })
		// Every status the controller writes passes through the watch; none may say the key it just made is missing.
		done := time.After(3 * time.Second)
		for {
			select {
			case ev := <-w.ResultChan():
				if got, ok := ev.Object.(*hoglakev1alpha1.HoglakeCluster); ok {
					ready := meta.FindStatusCondition(got.Status.Conditions, hoglakev1alpha1.ConditionReady)
					Expect(ready).NotTo(HaveField("Reason", "SecretNotFound"), "%+v", ready)
				}
			case <-done:
				Expect(k8sClient.Get(ctx, key(ns, "lake-signing-key"), &corev1.Secret{})).To(Succeed())
				return
			}
		}
	})

	It("is Ready with the server's version once the Deployments are available", func() {
		c := readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		got := &hoglakev1alpha1.HoglakeCluster{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key(ns, "lake"), got)).To(Succeed())
			g.Expect(got.Status.Version).To(Equal("9.9.9"))
			g.Expect(got.Status.Endpoint).To(Equal(render.ServerURL(c)))
			g.Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
		}).Should(Succeed())
	})

	It("stays Ready and keeps its version when the version call fails", func() {
		c := readyCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		Eventually(func() string {
			got := &hoglakev1alpha1.HoglakeCluster{}
			_ = k8sClient.Get(ctx, key(ns, "lake"), got)
			return got.Status.Version
		}).Should(Equal("9.9.9"))

		fake := fakes.For(ns)
		fake.SetInfo(http.StatusInternalServerError, "")
		calls := fake.InfoCalls()
		updateWith(c, func(c *hoglakev1alpha1.HoglakeCluster) { c.Annotations = map[string]string{"poke": "1"} })
		Eventually(fake.InfoCalls).Should(BeNumerically(">", calls))
		Consistently(func(g Gomega) {
			got := &hoglakev1alpha1.HoglakeCluster{}
			g.Expect(k8sClient.Get(ctx, key(ns, "lake"), got)).To(Succeed())
			g.Expect(got.Status.Version).To(Equal("9.9.9"))
			g.Expect(meta.IsStatusConditionTrue(got.Status.Conditions, hoglakev1alpha1.ConditionReady)).To(BeTrue())
		}, time.Second).Should(Succeed())
	})

	It("says the console can't list catalogs under Local", func() {
		createCluster(ns, hoglakev1alpha1.AuthModeLocal)
		Eventually(clusterCondition(ns, hoglakev1alpha1.ConditionConsoleUsable)).
			Should(haveCondition(metav1.ConditionFalse, "AuthWithoutLoginService"))

		other := newNamespace("cluster")
		createCluster(other, hoglakev1alpha1.AuthModeDisabled)
		Eventually(clusterCondition(other, hoglakev1alpha1.ConditionConsoleUsable)).
			Should(And(Not(BeNil()), HaveField("Status", metav1.ConditionTrue)))
	})

	It("keeps kubectl rollout restart's annotation on the server pods", func() {
		createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: render.ServerName(testCluster(ns, ""))}}
		Eventually(secretHashOf(ns)).ShouldNot(BeEmpty())
		const restartedAt = "kubectl.kubernetes.io/restartedAt"
		updateWith(d, func(d *appsv1.Deployment) { d.Spec.Template.Annotations[restartedAt] = "2026-12-16T15:00:00Z" })
		Consistently(func() map[string]string {
			_ = k8sClient.Get(ctx, client.ObjectKeyFromObject(d), d)
			return d.Spec.Template.Annotations
		}, 2*time.Second).Should(And(HaveKeyWithValue(restartedAt, "2026-12-16T15:00:00Z"), HaveKey(render.SecretHashAnnotation)))
	})

	It("reverts a hand edit of the server Deployment", func() {
		createCluster(ns, hoglakev1alpha1.AuthModeDisabled)
		d := &appsv1.Deployment{}
		Eventually(fetch(d, ns, "lake-api")).Should(Succeed())
		updateWith(d, func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Image = "example.com/hand-edited:1" })
		Eventually(func() string {
			_ = k8sClient.Get(ctx, key(ns, "lake-api"), d)
			return d.Spec.Template.Spec.Containers[0].Image
		}).Should(Equal(pinnedServerImage))
	})
})
