/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hoglakev1alpha1 "github.com/TomBurdge/hoglake-operator/api/v1alpha1"
	"github.com/TomBurdge/hoglake-operator/internal/hoglake"
	"github.com/TomBurdge/hoglake-operator/internal/hoglakeapi"
	"github.com/TomBurdge/hoglake-operator/internal/hoglaketoken"
	"github.com/TomBurdge/hoglake-operator/internal/render"
)

const (
	// catalogKeyIndex is <clusterRef.name>/<catalog name>: objects sharing it claim one hoglake catalog.
	catalogKeyIndex = ".catalogKey"
	// clusterRefIndex is the name of the cluster a catalog object refers to.
	clusterRefIndex = ".spec.clusterRef.name"
	operatorAuthor  = "hoglake-operator"

	reasonBackendUnavailable = "BackendUnavailable"
	reasonClusterNotReady    = "ClusterNotReady"
)

// HoglakeCatalogReconciler reconciles a HoglakeCatalog object
type HoglakeCatalogReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// ServerURL is the base URL (without /v1) the operator calls a cluster's hoglake at.
	ServerURL func(*hoglakev1alpha1.HoglakeCluster) string
	// HTTPClient calls hoglake.
	HTTPClient *http.Client
	// Now is the clock tokens are signed with.
	Now func() time.Time
	// Resync is how often a synced catalog is checked again: hoglake has no change notifications.
	Resync time.Duration

	// apiReader reads the signing-key Secret from the API server; SetupWithManager
	// sets it. The manager caches only Secrets' metadata.
	apiReader client.Reader
}

// notSynced is why a catalog is not Synced: its Ready reason and message.
// retry means back off and try again soon rather than waiting for Resync.
type notSynced struct {
	reason, message string
	retry           bool
}

func (n *notSynced) Error() string { return n.reason + ": " + n.message }

func unavailable(err error) error {
	return &notSynced{reason: reasonBackendUnavailable, message: err.Error(), retry: true}
}

// hoglakeError turns a hoglake error response into a reason: 5xx is
// BackendUnavailable (retried), anything else is Refused with "<code>: <detail>".
func hoglakeError(status int, body []byte) error {
	var e hoglakeapi.ApiError
	_ = json.Unmarshal(body, &e)
	msg := e.Error
	if e.Detail != nil {
		msg += ": " + *e.Detail
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	if status >= http.StatusInternalServerError {
		return &notSynced{reason: reasonBackendUnavailable, message: fmt.Sprintf("hoglake answered %d: %s", status, msg), retry: true}
	}
	return &notSynced{reason: "Refused", message: msg}
}

func catalogKey(c *hoglakev1alpha1.HoglakeCatalog) string {
	return c.Spec.ClusterRef.Name + "/" + c.CatalogName()
}

func attribution(c *hoglakev1alpha1.HoglakeCatalog) string {
	return "HoglakeCatalog " + c.Namespace + "/" + c.Name
}

// +kubebuilder:rbac:groups=hoglake.tomburdge.github.io,resources=hoglakecatalogs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hoglake.tomburdge.github.io,resources=hoglakecatalogs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hoglake.tomburdge.github.io,resources=hoglakecatalogs/finalizers,verbs=update
// +kubebuilder:rbac:groups=hoglake.tomburdge.github.io,resources=hoglakeclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile creates or adopts the catalog in hoglake and keeps its options in
// sync. It never drops a catalog: deleting the object leaves it in hoglake.
func (r *HoglakeCatalogReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cat := &hoglakev1alpha1.HoglakeCatalog{}
	if err := r.Get(ctx, req.NamespacedName, cat); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	orig := cat.DeepCopy()
	cat.Status.ObservedGeneration = cat.Generation
	cat.Status.CatalogName = cat.CatalogName()

	err := r.sync(ctx, cat)
	var why *notSynced
	switch {
	case err == nil:
		setCatalogReady(cat, metav1.ConditionTrue, "Synced", fmt.Sprintf("catalog %s is in sync", cat.CatalogName()))
	case errors.As(err, &why):
		setCatalogReady(cat, metav1.ConditionFalse, why.reason, why.message)
	default:
		return ctrl.Result{}, err
	}
	if !equality.Semantic.DeepEqual(orig.Status, cat.Status) {
		if err := r.Status().Update(ctx, cat); err != nil {
			return ctrl.Result{}, err
		}
	}
	if why != nil && why.retry {
		return ctrl.Result{}, err // backoff
	}
	return ctrl.Result{RequeueAfter: r.Resync}, nil
}

func setCatalogReady(c *hoglakev1alpha1.HoglakeCatalog, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{
		Type: hoglakev1alpha1.ConditionReady, Status: status, Reason: reason, Message: message, ObservedGeneration: c.Generation,
	})
}

// sync runs the reconcile steps in order. It returns a *notSynced for every
// outcome the status reports, and other errors for Kubernetes API failures.
func (r *HoglakeCatalogReconciler) sync(ctx context.Context, cat *hoglakev1alpha1.HoglakeCatalog) error {
	// 1. Find the cluster.
	cluster := &hoglakev1alpha1.HoglakeCluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: cat.Namespace, Name: cat.Spec.ClusterRef.Name}, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return &notSynced{reason: "ClusterNotFound", message: fmt.Sprintf("HoglakeCluster %s not found", cat.Spec.ClusterRef.Name)}
		}
		return err
	}
	if !meta.IsStatusConditionTrue(cluster.Status.Conditions, hoglakev1alpha1.ConditionReady) {
		return &notSynced{reason: reasonClusterNotReady, message: fmt.Sprintf("HoglakeCluster %s is not Ready", cluster.Name)}
	}
	// One object per catalog. Checked before any request, so a losing object never creates the catalog.
	owner, err := r.claimant(ctx, cat)
	if err != nil {
		return err
	}
	if owner != cat.Name {
		return &notSynced{reason: "Conflict", message: fmt.Sprintf(
			"catalog %s on HoglakeCluster %s is claimed by HoglakeCatalog %s", cat.CatalogName(), cluster.Name, owner)}
	}
	// 2. Get a token.
	key, err := r.signingKey(ctx, cluster)
	if err != nil {
		return err
	}
	api, err := hoglake.NewClient(r.ServerURL(cluster), r.HTTPClient, key, cat.CatalogName(), r.Now)
	if err != nil {
		return err
	}
	// 3. Create or adopt, then 5. sync options.
	if err := r.createOrAdopt(ctx, api, cat); err != nil {
		return err
	}
	return r.syncOptions(ctx, api, cat)
}

// claimant names the object that owns cat's catalog: the oldest claiming it, ties broken by name.
func (r *HoglakeCatalogReconciler) claimant(ctx context.Context, cat *hoglakev1alpha1.HoglakeCatalog) (string, error) {
	var list hoglakev1alpha1.HoglakeCatalogList
	if err := r.List(ctx, &list, client.InNamespace(cat.Namespace), client.MatchingFields{catalogKeyIndex: catalogKey(cat)}); err != nil {
		return "", err
	}
	owner := cat
	for i := range list.Items {
		o := &list.Items[i]
		if o.CreationTimestamp.Before(&owner.CreationTimestamp) ||
			(o.CreationTimestamp.Equal(&owner.CreationTimestamp) && o.Name < owner.Name) {
			owner = o
		}
	}
	return owner.Name, nil
}

// signingKey reads the cluster's key under Local; under Disabled there is none.
func (r *HoglakeCatalogReconciler) signingKey(ctx context.Context, cluster *hoglakev1alpha1.HoglakeCluster) (*hoglaketoken.SigningKey, error) {
	if cluster.Spec.Auth.Mode != hoglakev1alpha1.AuthModeLocal {
		return nil, nil
	}
	name := render.SigningKeySecretName(cluster)
	var reader client.Reader = r.Client
	if r.apiReader != nil {
		reader = r.apiReader
	}
	s := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: name}, s); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &notSynced{reason: reasonClusterNotReady, message: fmt.Sprintf("Secret %s not found", name)}
		}
		return nil, err
	}
	key, err := hoglaketoken.DecodeKey(string(s.Data[render.SigningKeyKey]))
	if err != nil {
		return nil, &notSynced{reason: reasonClusterNotReady, message: fmt.Sprintf("Secret %s: %v", name, err)}
	}
	return key, nil
}

func (r *HoglakeCatalogReconciler) createOrAdopt(ctx context.Context, api *hoglakeapi.ClientWithResponses, cat *hoglakev1alpha1.HoglakeCatalog) error {
	name := cat.CatalogName()
	got, err := api.GetCatalogWithResponse(ctx, name)
	if err != nil {
		return unavailable(err)
	}
	switch got.StatusCode() {
	case http.StatusOK:
		return checkDataPath(cat, got.JSON200)
	case http.StatusNotFound:
	default:
		return hoglakeError(got.StatusCode(), got.Body)
	}

	author, message := operatorAuthor, attribution(cat)
	created, err := api.CreateCatalogWithResponse(ctx, hoglakeapi.CreateCatalogJSONRequestBody{
		Name: name, DataPath: cat.Spec.DataPath, Author: &author, Message: &message,
	})
	if err != nil {
		return unavailable(err) // the next attempt starts with getCatalog, so an unseen commit is adopted
	}
	if created.JSON201 != nil {
		return checkDataPath(cat, created.JSON201)
	}
	var e hoglakeapi.ApiError
	_ = json.Unmarshal(created.Body, &e)
	if created.StatusCode() != http.StatusConflict && e.Error != "commit_outcome_unknown" {
		return hoglakeError(created.StatusCode(), created.Body)
	}
	// Created meanwhile, or the commit may have happened: re-read before deciding anything.
	again, err := api.GetCatalogWithResponse(ctx, name)
	if err != nil {
		return unavailable(err)
	}
	switch again.StatusCode() {
	case http.StatusOK:
		return checkDataPath(cat, again.JSON200)
	case http.StatusNotFound:
		return &notSynced{reason: reasonBackendUnavailable, message: "creating the catalog had an unknown outcome and it does not exist yet", retry: true}
	}
	return hoglakeError(again.StatusCode(), again.Body)
}

func checkDataPath(cat *hoglakev1alpha1.HoglakeCatalog, c *hoglakeapi.Catalog) error {
	if c.DataPath != cat.Spec.DataPath {
		return &notSynced{reason: "DataPathMismatch", message: fmt.Sprintf(
			"catalog %s exists with data_path %s, not %s", c.Name, c.DataPath, cat.Spec.DataPath)}
	}
	return nil
}

// syncOptions patches the options the spec sets that differ from hoglake's.
func (r *HoglakeCatalogReconciler) syncOptions(ctx context.Context, api *hoglakeapi.ClientWithResponses, cat *hoglakev1alpha1.HoglakeCatalog) error {
	name := cat.CatalogName()
	got, err := api.GetCatalogOptionsWithResponse(ctx, name)
	if err != nil {
		return unavailable(err)
	}
	if got.JSON200 == nil {
		return hoglakeError(got.StatusCode(), got.Body)
	}
	// Built by hand: the generated body sends snapshot_retention_seconds: null
	// when unset, and hoglake reads null as unlimited retention.
	patch := map[string]any{}
	if want := cat.Spec.SnapshotRetentionSeconds; want != nil &&
		(got.JSON200.SnapshotRetentionSeconds == nil || *got.JSON200.SnapshotRetentionSeconds != *want) {
		patch["snapshot_retention_seconds"] = *want
	}
	if want := cat.Spec.ConsumerFloor; want != nil && *want != got.JSON200.ConsumerFloor {
		patch["consumer_floor"] = *want
	}
	if len(patch) == 0 {
		return nil
	}
	patch["author"], patch["message"] = operatorAuthor, attribution(cat)
	body, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	resp, err := api.PatchCatalogOptionsWithBodyWithResponse(ctx, name, "application/json", bytes.NewReader(body))
	if err != nil {
		return unavailable(err)
	}
	if resp.JSON200 == nil {
		return hoglakeError(resp.StatusCode(), resp.Body)
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *HoglakeCatalogReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.apiReader = mgr.GetAPIReader()
	indexer := mgr.GetFieldIndexer()
	if err := indexer.IndexField(context.Background(), &hoglakev1alpha1.HoglakeCatalog{}, catalogKeyIndex,
		func(o client.Object) []string { return []string{catalogKey(o.(*hoglakev1alpha1.HoglakeCatalog))} }); err != nil {
		return err
	}
	if err := indexer.IndexField(context.Background(), &hoglakev1alpha1.HoglakeCatalog{}, clusterRefIndex,
		func(o client.Object) []string {
			return []string{o.(*hoglakev1alpha1.HoglakeCatalog).Spec.ClusterRef.Name}
		}); err != nil {
		return err
	}
	onlyDeletes := predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		UpdateFunc:  func(event.UpdateEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&hoglakev1alpha1.HoglakeCatalog{}).
		Watches(&hoglakev1alpha1.HoglakeCluster{}, handler.EnqueueRequestsFromMapFunc(r.catalogsOfCluster)).
		Watches(&hoglakev1alpha1.HoglakeCatalog{}, handler.EnqueueRequestsFromMapFunc(r.rivals), builder.WithPredicates(onlyDeletes)).
		Named("hoglakecatalog").
		Complete(r)
}

// catalogsOfCluster maps a cluster to the catalog objects that refer to it.
func (r *HoglakeCatalogReconciler) catalogsOfCluster(ctx context.Context, o client.Object) []reconcile.Request {
	return r.requests(ctx, o.GetNamespace(), clusterRefIndex, o.GetName())
}

// rivals maps a deleted catalog object to the others that claim the same catalog.
func (r *HoglakeCatalogReconciler) rivals(ctx context.Context, o client.Object) []reconcile.Request {
	return r.requests(ctx, o.GetNamespace(), catalogKeyIndex, catalogKey(o.(*hoglakev1alpha1.HoglakeCatalog)))
}

func (r *HoglakeCatalogReconciler) requests(ctx context.Context, ns, index, value string) []reconcile.Request {
	var list hoglakev1alpha1.HoglakeCatalogList
	if err := r.List(ctx, &list, client.InNamespace(ns), client.MatchingFields{index: value}); err != nil {
		logf.FromContext(ctx).Error(err, "Listing catalogs", "index", index, "value", value)
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for _, c := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&c)})
	}
	return reqs
}
