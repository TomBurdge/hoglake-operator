/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package render

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	"github.com/TomBurdge/hoglake-operator/api/v1alpha1"
)

const (
	serverImage = "ghcr.io/posthog/hoglake-server:d510e91bddd2d9400718db6f5da76225093e153d"
	webuiImage  = "ghcr.io/posthog/hoglake-webui:d510e91bddd2d9400718db6f5da76225093e153d"
	jdbcURL     = "jdbc:postgresql://pg:5432/hoglake"
	namespace   = "default"
	apiName     = "lake-api"
	clusterName = "lake"
)

func testCluster() *v1alpha1.HoglakeCluster {
	return &v1alpha1.HoglakeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
		Spec: v1alpha1.HoglakeClusterSpec{
			Image: serverImage,
			Postgres: v1alpha1.PostgresSpec{
				JDBCURL:              jdbcURL,
				CredentialsSecretRef: corev1.LocalObjectReference{Name: "pg-creds"},
			},
			S3: v1alpha1.S3Spec{
				Endpoint:             "http://s3:9000",
				Region:               "us-east-1",
				PathStyle:            new(true),
				CredentialsSecretRef: &corev1.LocalObjectReference{Name: "s3-creds"},
			},
			Auth:  v1alpha1.AuthSpec{Mode: v1alpha1.AuthModeDisabled},
			Webui: v1alpha1.WebuiSpec{Image: webuiImage},
			Env:   []corev1.EnvVar{{Name: "HOGLAKE_COMPACTION_INTERVAL_MS", Value: "1000"}},
		},
	}
}

func secretEnv(name, secret, key string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key,
	}}}
}

func renderedServerEnv(t *testing.T, c *v1alpha1.HoglakeCluster) []corev1.EnvVar {
	t.Helper()
	cs := ServerDeployment(c, "hash").Spec.Template.Spec.Containers
	if len(cs) != 1 {
		t.Fatalf("server pod has %d containers, want 1", len(cs))
	}
	return cs[0].Env
}

func findEnv(env []corev1.EnvVar, name string) *corev1.EnvVar {
	for i := range env {
		if env[i].Name == name {
			return &env[i]
		}
	}
	return nil
}

func TestServerEnvDisabled(t *testing.T) {
	want := []corev1.EnvVar{
		{Name: "HOGLAKE_INSTANCE_NAME", Value: clusterName},
		{Name: "HOGLAKE_JDBC_URL", Value: jdbcURL},
		secretEnv("HOGLAKE_DB_USER", "pg-creds", "username"),
		secretEnv("HOGLAKE_DB_PASSWORD", "pg-creds", "password"),
		{Name: "HOGLAKE_S3_ENDPOINT", Value: "http://s3:9000"},
		{Name: "HOGLAKE_S3_REGION", Value: "us-east-1"},
		{Name: "HOGLAKE_S3_PATH_STYLE", Value: "true"},
		secretEnv("HOGLAKE_S3_ACCESS_KEY", "s3-creds", "accessKey"),
		secretEnv("HOGLAKE_S3_SECRET_KEY", "s3-creds", "secretKey"),
		{Name: "HOGLAKE_AUTH_MODE", Value: "off"},
		{Name: "HOGLAKE_COMPACTION_INTERVAL_MS", Value: "1000"},
	}
	if got := renderedServerEnv(t, testCluster()); !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("env =\n%v\nwant\n%v", got, want)
	}
}

func TestServerEnvOmitsUnset(t *testing.T) {
	c := testCluster()
	c.Spec.S3 = v1alpha1.S3Spec{}
	env := renderedServerEnv(t, c)
	for _, name := range []string{"HOGLAKE_S3_ENDPOINT", "HOGLAKE_S3_REGION", "HOGLAKE_S3_PATH_STYLE", "HOGLAKE_S3_ACCESS_KEY", "HOGLAKE_S3_SECRET_KEY"} {
		if e := findEnv(env, name); e != nil {
			t.Errorf("%s is set (%v), want absent", name, *e)
		}
	}
}

func TestServerEnvLocal(t *testing.T) {
	c := testCluster()
	c.Spec.Auth.Mode = v1alpha1.AuthModeLocal
	env := renderedServerEnv(t, c)
	if e := findEnv(env, "HOGLAKE_AUTH_MODE"); e == nil || e.Value != "local" {
		t.Errorf("HOGLAKE_AUTH_MODE = %v, want local", e)
	}
	want := secretEnv("HOGLAKE_AUTH_SIGNING_KEY", "lake-signing-key", "signingKey")
	if e := findEnv(env, "HOGLAKE_AUTH_SIGNING_KEY"); e == nil || !equality.Semantic.DeepEqual(*e, want) {
		t.Errorf("HOGLAKE_AUTH_SIGNING_KEY = %v, want %v", e, want)
	}
}

func httpProbe(path string) corev1.ProbeHandler {
	return corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromString("http")}}
}

func TestServerDeploymentShape(t *testing.T) {
	c := testCluster()
	c.Spec.ServiceAccountName = apiName
	d := ServerDeployment(c, "abc123")
	if d.Name != apiName || d.Namespace != namespace {
		t.Errorf("name = %s/%s, want default/lake-api", d.Namespace, d.Name)
	}
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 1 {
		t.Errorf("replicas = %v, want 1", d.Spec.Replicas)
	}
	if d.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType || d.Spec.Strategy.RollingUpdate == nil ||
		d.Spec.Strategy.RollingUpdate.MaxUnavailable == nil || d.Spec.Strategy.RollingUpdate.MaxUnavailable.IntValue() != 0 {
		t.Errorf("strategy = %+v, want RollingUpdate with maxUnavailable 0", d.Spec.Strategy)
	}
	pod := d.Spec.Template
	if got := pod.Annotations["hoglake.tomburdge.github.io/secret-hash"]; got != "abc123" {
		t.Errorf("secret-hash annotation = %q, want abc123", got)
	}
	if pod.Spec.ServiceAccountName != apiName {
		t.Errorf("serviceAccountName = %q, want lake-api", pod.Spec.ServiceAccountName)
	}
	if sc := pod.Spec.SecurityContext; sc == nil || sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		t.Errorf("pod securityContext = %+v, want runAsNonRoot true", sc)
	}
	ctr := pod.Spec.Containers[0]
	if ctr.Image != serverImage {
		t.Errorf("image = %q", ctr.Image)
	}
	if len(ctr.Ports) != 1 || ctr.Ports[0].Name != "http" || ctr.Ports[0].ContainerPort != 8080 {
		t.Errorf("ports = %+v, want http 8080", ctr.Ports)
	}
	if ctr.LivenessProbe == nil || !equality.Semantic.DeepEqual(ctr.LivenessProbe.ProbeHandler, httpProbe("/livez")) {
		t.Errorf("liveness = %+v, want GET /livez on http", ctr.LivenessProbe)
	}
	if ctr.ReadinessProbe == nil || !equality.Semantic.DeepEqual(ctr.ReadinessProbe.ProbeHandler, httpProbe("/healthz")) {
		t.Errorf("readiness = %+v, want GET /healthz on http", ctr.ReadinessProbe)
	}
	if ctr.StartupProbe == nil || !equality.Semantic.DeepEqual(ctr.StartupProbe.ProbeHandler, httpProbe("/livez")) ||
		ctr.StartupProbe.PeriodSeconds*ctr.StartupProbe.FailureThreshold < 300 {
		t.Errorf("startup = %+v, want GET /livez on http allowing at least 5 minutes (migrations run at boot)", ctr.StartupProbe)
	}

	c.Spec.Replicas = ptr.To[int32](3)
	if r := ServerDeployment(c, "abc123").Spec.Replicas; r == nil || *r != 3 {
		t.Errorf("replicas = %v, want 3", r)
	}
}

func TestWebui(t *testing.T) {
	d := WebuiDeployment(testCluster())
	if d.Name != "lake-webui" {
		t.Errorf("name = %q, want lake-webui", d.Name)
	}
	ctr := d.Spec.Template.Spec.Containers[0]
	if ctr.Image != webuiImage {
		t.Errorf("image = %q", ctr.Image)
	}
	want := []corev1.EnvVar{{Name: "HOGLAKE_API", Value: "http://lake-api.default.svc.cluster.local:8080"}}
	if !equality.Semantic.DeepEqual(ctr.Env, want) {
		t.Errorf("env = %v, want %v", ctr.Env, want)
	}
	if len(ctr.Ports) != 1 || ctr.Ports[0].Name != "http" || ctr.Ports[0].ContainerPort != 8080 {
		t.Errorf("ports = %+v, want http 8080", ctr.Ports)
	}
	for _, p := range []*corev1.Probe{ctr.LivenessProbe, ctr.ReadinessProbe} {
		if p == nil || !equality.Semantic.DeepEqual(p.ProbeHandler, httpProbe("/health")) {
			t.Errorf("probe = %+v, want GET /health on http (8080)", p)
		}
	}
}

func TestServices(t *testing.T) {
	c := testCluster()
	for _, tc := range []struct {
		svc       *corev1.Service
		name      string
		component string
		deploy    *appsv1.Deployment
	}{
		{ServerService(c), apiName, "api", ServerDeployment(c, "")},
		{WebuiService(c), "lake-webui", "webui", WebuiDeployment(c)},
	} {
		s := tc.svc
		if s.Name != tc.name || s.Namespace != namespace {
			t.Errorf("service = %s/%s, want default/%s", s.Namespace, s.Name, tc.name)
		}
		if s.Spec.Selector["app.kubernetes.io/component"] != tc.component || s.Spec.Selector["app.kubernetes.io/instance"] != clusterName {
			t.Errorf("%s selector = %v, want component %s of instance lake", tc.name, s.Spec.Selector, tc.component)
		}
		for k, v := range s.Spec.Selector {
			if tc.deploy.Spec.Template.Labels[k] != v {
				t.Errorf("%s selector %s=%s does not match its pods' labels %v", tc.name, k, v, tc.deploy.Spec.Template.Labels)
			}
		}
		if len(s.Spec.Ports) != 1 || s.Spec.Ports[0].Port != 8080 || s.Spec.Ports[0].TargetPort != intstr.FromString("http") {
			t.Errorf("%s ports = %+v, want 8080 → http", tc.name, s.Spec.Ports)
		}
	}
}

func TestLabels(t *testing.T) {
	d := ServerDeployment(testCluster(), "")
	want := map[string]string{
		"app.kubernetes.io/name":       "hoglake",
		"app.kubernetes.io/instance":   clusterName,
		"app.kubernetes.io/component":  "api",
		"app.kubernetes.io/managed-by": "hoglake-operator",
	}
	if !equality.Semantic.DeepEqual(d.Labels, want) {
		t.Errorf("labels = %v, want %v", d.Labels, want)
	}
}

func TestSigningKeySecret(t *testing.T) {
	s := SigningKeySecret(testCluster(), "encoded")
	if s.Name != "lake-signing-key" || s.Namespace != namespace || string(s.Data["signingKey"]) != "encoded" {
		t.Errorf("secret = %s/%s data %v, want default/lake-signing-key with signingKey", s.Namespace, s.Name, s.Data)
	}
}

func TestSecretHash(t *testing.T) {
	a := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "pg-creds", Namespace: namespace},
		Data: map[string][]byte{"username": []byte("hoglake"), "password": []byte("secret")}}
	b := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s3-creds", Namespace: namespace},
		Data: map[string][]byte{"accessKey": []byte("ak"), "secretKey": []byte("sk")}}
	h := SecretHash(a, b)
	if len(h) != 16 {
		t.Errorf("hash %q has length %d, want 16", h, len(h))
	}
	if SecretHash(b, a) != h {
		t.Error("hash depends on argument order")
	}
	changed := a.DeepCopy()
	changed.Data["password"] = []byte("secreu")
	if SecretHash(changed, b) == h {
		t.Error("hash did not change when one byte of data changed")
	}
}
