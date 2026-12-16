/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hoglakev1alpha1 "github.com/TomBurdge/hoglake-operator/api/v1alpha1"
	"github.com/TomBurdge/hoglake-operator/internal/hoglakeapi"
	"github.com/TomBurdge/hoglake-operator/internal/hoglaketoken"
	"github.com/TomBurdge/hoglake-operator/internal/render"
)

const (
	// secretRefsIndex lists the Postgres and S3 Secret names a cluster references.
	secretRefsIndex = ".spec.secretRefs"
	// versionRetry is how soon to retry GET /v1/info after it failed.
	versionRetry = 30 * time.Second
)

// HoglakeClusterReconciler reconciles a HoglakeCluster object
type HoglakeClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// ServerURL is the base URL (without /v1) the operator calls hoglake at.
	ServerURL func(*hoglakev1alpha1.HoglakeCluster) string
	// HTTPClient calls hoglake.
	HTTPClient *http.Client

	// apiReader reads Secrets from the API server; SetupWithManager sets it. The
	// manager caches only Secrets' metadata, so it never holds every Secret in the
	// cluster, and a Secret this controller just created is visible at once.
	apiReader client.Reader
}

// secrets reads Secrets uncached, falling back to Client when SetupWithManager wasn't called.
func (r *HoglakeClusterReconciler) secrets() client.Reader {
	if r.apiReader != nil {
		return r.apiReader
	}
	return r.Client
}

// +kubebuilder:rbac:groups=hoglake.tomburdge.github.io,resources=hoglakeclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hoglake.tomburdge.github.io,resources=hoglakeclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hoglake.tomburdge.github.io,resources=hoglakeclusters/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create

// Reconcile renders the cluster's server and webui, and reports whether they are available.
func (r *HoglakeClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &hoglakev1alpha1.HoglakeCluster{}
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	orig := c.DeepCopy()
	webui := ptr.Deref(c.Spec.Webui.Enabled, true)
	setConsoleCondition(c, webui)
	c.Status.ObservedGeneration = c.Generation
	c.Status.Endpoint = render.ServerURL(c)

	if c.Spec.Auth.Mode == hoglakev1alpha1.AuthModeLocal {
		if err := r.ensureSigningKey(ctx, c); err != nil {
			return ctrl.Result{}, err
		}
	}
	secrets, reason, problem, err := r.readSecrets(ctx, c)
	if err != nil {
		return ctrl.Result{}, err
	}
	if problem != "" {
		// The Secret watch brings this cluster back when the Secret changes.
		setReady(c, metav1.ConditionFalse, reason, problem)
		return ctrl.Result{}, r.updateStatus(ctx, orig, c)
	}

	if err := r.applyChildren(ctx, c, render.SecretHash(secrets...), webui); err != nil {
		return ctrl.Result{}, err
	}

	result := ctrl.Result{}
	ready, why, err := r.available(ctx, c, webui)
	if err != nil {
		return ctrl.Result{}, err
	}
	if ready {
		setReady(c, metav1.ConditionTrue, "Available", "the hoglake server is available")
		if v, err := r.version(ctx, c); err != nil {
			logf.FromContext(ctx).Info("Could not read the hoglake version; keeping the last one", "error", err.Error())
			result.RequeueAfter = versionRetry
		} else {
			c.Status.Version = v
		}
	} else {
		setReady(c, metav1.ConditionFalse, "Unavailable", why)
	}
	return result, r.updateStatus(ctx, orig, c)
}

func setReady(c *hoglakev1alpha1.HoglakeCluster, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{
		Type: hoglakev1alpha1.ConditionReady, Status: status, Reason: reason, Message: message, ObservedGeneration: c.Generation,
	})
}

func setConsoleCondition(c *hoglakev1alpha1.HoglakeCluster, webui bool) {
	cond := metav1.Condition{
		Type: hoglakev1alpha1.ConditionConsoleUsable, Status: metav1.ConditionTrue, ObservedGeneration: c.Generation,
		Reason: "AuthDisabled", Message: "auth is Disabled, so the console needs no token",
	}
	switch {
	case !webui:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "WebuiDisabled", "webui.enabled is false"
	case c.Spec.Auth.Mode == hoglakev1alpha1.AuthModeLocal:
		cond.Status, cond.Reason = metav1.ConditionFalse, "AuthWithoutLoginService"
		cond.Message = "under Local auth the console sends no token, so it cannot list catalogs without a login service"
	}
	meta.SetStatusCondition(&c.Status.Conditions, cond)
}

func (r *HoglakeClusterReconciler) updateStatus(ctx context.Context, orig, c *hoglakev1alpha1.HoglakeCluster) error {
	if equality.Semantic.DeepEqual(orig.Status, c.Status) {
		return nil
	}
	return r.Status().Update(ctx, c)
}

// ensureSigningKey creates the signing-key Secret if it is missing. It never
// updates it: a new key would invalidate every client token already issued.
func (r *HoglakeClusterReconciler) ensureSigningKey(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster) error {
	err := r.secrets().Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: render.SigningKeySecretName(c)}, &corev1.Secret{})
	if !apierrors.IsNotFound(err) {
		return err
	}
	key, err := hoglaketoken.GenerateKey()
	if err != nil {
		return err
	}
	s := render.SigningKeySecret(c, key.Encode())
	if err := controllerutil.SetControllerReference(c, s, r.Scheme); err != nil {
		return err
	}
	return r.Create(ctx, s)
}

// readSecrets reads every Secret the server needs. When one is missing, lacks a
// key or holds an unusable signing key, it returns a reason and a message instead.
func (r *HoglakeClusterReconciler) readSecrets(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster) (
	secrets []*corev1.Secret, reason, problem string, err error) {
	type ref struct {
		name string
		keys []string
	}
	refs := []ref{{c.Spec.Postgres.CredentialsSecretRef.Name, []string{"username", "password"}}}
	if s3 := c.Spec.S3.CredentialsSecretRef; s3 != nil {
		refs = append(refs, ref{s3.Name, []string{"accessKey", "secretKey"}})
	}
	local := c.Spec.Auth.Mode == hoglakev1alpha1.AuthModeLocal
	if local {
		refs = append(refs, ref{render.SigningKeySecretName(c), []string{render.SigningKeyKey}})
	}
	for _, ref := range refs {
		s := &corev1.Secret{}
		if err := r.secrets().Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: ref.name}, s); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, "SecretNotFound", fmt.Sprintf("Secret %s not found", ref.name), nil
			}
			return nil, "", "", err
		}
		for _, k := range ref.keys {
			if _, ok := s.Data[k]; !ok {
				return nil, "SecretNotFound", fmt.Sprintf("Secret %s has no key %s", ref.name, k), nil
			}
		}
		secrets = append(secrets, s)
	}
	if local {
		if _, err := hoglaketoken.DecodeKey(string(secrets[len(secrets)-1].Data[render.SigningKeyKey])); err != nil {
			return nil, "InvalidSigningKey", fmt.Sprintf("Secret %s: %v", render.SigningKeySecretName(c), err), nil
		}
	}
	return secrets, "", "", nil
}

func (r *HoglakeClusterReconciler) applyChildren(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster, hash string, webui bool) error {
	if err := r.applyDeployment(ctx, c, render.ServerDeployment(c, hash)); err != nil {
		return err
	}
	if err := r.applyService(ctx, c, render.ServerService(c)); err != nil {
		return err
	}
	if webui {
		if err := r.applyDeployment(ctx, c, render.WebuiDeployment(c)); err != nil {
			return err
		}
		return r.applyService(ctx, c, render.WebuiService(c))
	}
	objMeta := metav1.ObjectMeta{Name: render.WebuiName(c), Namespace: c.Namespace}
	if err := r.deleteOwned(ctx, c, &appsv1.Deployment{ObjectMeta: objMeta}); err != nil {
		return err
	}
	return r.deleteOwned(ctx, c, &corev1.Service{ObjectMeta: objMeta})
}

func (r *HoglakeClusterReconciler) applyDeployment(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster, want *appsv1.Deployment) error {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: want.Name, Namespace: want.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, d, func() error {
		// Keep pod-template annotations others set, such as kubectl rollout restart's; ours win.
		annotations := maps.Clone(d.Spec.Template.Annotations)
		if annotations == nil {
			annotations = map[string]string{}
		}
		maps.Copy(annotations, want.Spec.Template.Annotations)
		d.Labels = want.Labels
		d.Spec = want.Spec
		d.Spec.Template.Annotations = annotations
		return controllerutil.SetControllerReference(c, d, r.Scheme)
	})
	return err
}

func (r *HoglakeClusterReconciler) applyService(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster, want *corev1.Service) error {
	s := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: want.Name, Namespace: want.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, s, func() error {
		// Only the fields the operator owns: the rest (clusterIP and friends) is the API server's.
		s.Labels = want.Labels
		s.Spec.Selector = want.Spec.Selector
		s.Spec.Ports = want.Spec.Ports
		return controllerutil.SetControllerReference(c, s, r.Scheme)
	})
	return err
}

// deleteOwned deletes obj if this cluster controls it, and leaves anyone else's alone.
func (r *HoglakeClusterReconciler) deleteOwned(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster, obj client.Object) error {
	if err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(obj, c) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, obj))
}

// available says whether the server Deployment, and the webui's when enabled, are Available.
func (r *HoglakeClusterReconciler) available(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster, webui bool) (bool, string, error) {
	names := []string{render.ServerName(c)}
	if webui {
		names = append(names, render.WebuiName(c))
	}
	for _, name := range names {
		d := &appsv1.Deployment{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: name}, d); err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("Deployment %s not found", name), nil
			}
			return false, "", err
		}
		if !deploymentAvailable(d) {
			return false, fmt.Sprintf("Deployment %s is not available", name), nil
		}
	}
	return true, "", nil
}

func deploymentAvailable(d *appsv1.Deployment) bool {
	for _, cond := range d.Status.Conditions {
		if cond.Type == appsv1.DeploymentAvailable {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

func (r *HoglakeClusterReconciler) version(ctx context.Context, c *hoglakev1alpha1.HoglakeCluster) (string, error) {
	api, err := hoglakeapi.NewClientWithResponses(r.ServerURL(c)+"/v1", hoglakeapi.WithHTTPClient(r.HTTPClient))
	if err != nil {
		return "", err
	}
	resp, err := api.GetInstanceInfoWithResponse(ctx)
	if err != nil {
		return "", err
	}
	if resp.JSON200 == nil {
		return "", fmt.Errorf("GET /v1/info answered %s", resp.Status())
	}
	return resp.JSON200.Version, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *HoglakeClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.apiReader = mgr.GetAPIReader()
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &hoglakev1alpha1.HoglakeCluster{}, secretRefsIndex,
		func(o client.Object) []string {
			c := o.(*hoglakev1alpha1.HoglakeCluster)
			refs := []string{c.Spec.Postgres.CredentialsSecretRef.Name}
			if s3 := c.Spec.S3.CredentialsSecretRef; s3 != nil {
				refs = append(refs, s3.Name)
			}
			return refs
		}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&hoglakev1alpha1.HoglakeCluster{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}, builder.OnlyMetadata).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.clustersForSecret), builder.OnlyMetadata).
		Named("hoglakecluster").
		Complete(r)
}

// clustersForSecret maps a Secret to the clusters that reference it.
func (r *HoglakeClusterReconciler) clustersForSecret(ctx context.Context, s client.Object) []reconcile.Request {
	var list hoglakev1alpha1.HoglakeClusterList
	if err := r.List(ctx, &list, client.InNamespace(s.GetNamespace()), client.MatchingFields{secretRefsIndex: s.GetName()}); err != nil {
		logf.FromContext(ctx).Error(err, "Listing clusters for a Secret", "secret", s.GetName())
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for _, c := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&c)})
	}
	return reqs
}
