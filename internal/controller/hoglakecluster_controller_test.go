/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hoglakev1alpha1 "github.com/TomBurdge/hoglake-operator/api/v1alpha1"
)

var _ = Describe("HoglakeCluster Controller", func() {
	Context("When reconciling a resource", func() {
		const (
			resourceName      = "test-resource"
			resourceNamespace = "default"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: resourceNamespace,
		}
		hoglakecluster := &hoglakev1alpha1.HoglakeCluster{}

		BeforeEach(func() {
			By("creating the custom resource for the Kind HoglakeCluster")
			err := k8sClient.Get(ctx, typeNamespacedName, hoglakecluster)
			if err != nil && errors.IsNotFound(err) {
				resource := &hoglakev1alpha1.HoglakeCluster{
					ObjectMeta: metav1.ObjectMeta{
						Name:      resourceName,
						Namespace: resourceNamespace,
					},
					Spec: hoglakev1alpha1.HoglakeClusterSpec{
						Image: pinnedServerImage,
						Postgres: hoglakev1alpha1.PostgresSpec{
							JDBCURL:              "jdbc:postgresql://pg:5432/hoglake",
							CredentialsSecretRef: corev1.LocalObjectReference{Name: "pg-creds"},
						},
						Webui: hoglakev1alpha1.WebuiSpec{Image: pinnedWebuiImage},
					},
				}
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
			}
		})

		AfterEach(func() {
			// TODO(user): Cleanup logic after each test, like removing the resource instance.
			resource := &hoglakev1alpha1.HoglakeCluster{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance HoglakeCluster")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})
		It("should successfully reconcile the resource", func() {
			By("Reconciling the created resource")
			controllerReconciler := &HoglakeClusterReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			// TODO(user): Add more specific assertions depending on your controller's reconciliation logic.
			// Example: If you expect a certain status condition after reconciliation, verify it here.
		})
	})
})
