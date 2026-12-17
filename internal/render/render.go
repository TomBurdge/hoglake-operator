/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

// Package render builds the Kubernetes objects a HoglakeCluster runs on.
// Owner references are set by the controller.
package render

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	"github.com/TomBurdge/hoglake-operator/api/v1alpha1"
)

const (
	// SecretHashAnnotation on the server pod template changes when a referenced Secret does.
	SecretHashAnnotation = "hoglake.tomburdge.github.io/secret-hash"
	// SigningKeyKey is the signing-key Secret's data key.
	SigningKeyKey = "signingKey"

	port      = 8080
	portName  = "http"
	component = "app.kubernetes.io/component"
)

// ServerName names the server Deployment and Service.
func ServerName(c *v1alpha1.HoglakeCluster) string { return c.Name + "-api" }

// WebuiName names the webui Deployment and Service.
func WebuiName(c *v1alpha1.HoglakeCluster) string { return c.Name + "-webui" }

// SigningKeySecretName names the Secret holding the Local signing key.
func SigningKeySecretName(c *v1alpha1.HoglakeCluster) string { return c.Name + "-signing-key" }

// ServerURL is the server's in-cluster URL. It is fully qualified because
// the console's nginx resolver ignores search domains.
func ServerURL(c *v1alpha1.HoglakeCluster) string {
	return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", ServerName(c), c.Namespace, port)
}

func selector(c *v1alpha1.HoglakeCluster, comp string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":     "hoglake",
		"app.kubernetes.io/instance": c.Name,
		component:                    comp,
	}
}

func labels(c *v1alpha1.HoglakeCluster, comp string) map[string]string {
	l := selector(c, comp)
	l["app.kubernetes.io/managed-by"] = "hoglake-operator"
	return l
}

func meta(c *v1alpha1.HoglakeCluster, name, comp string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: c.Namespace, Labels: labels(c, comp)}
}

func value(name, v string) corev1.EnvVar { return corev1.EnvVar{Name: name, Value: v} }

func fromSecret(name, secret, key string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key,
	}}}
}

func httpGet(path string) corev1.ProbeHandler {
	return corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromString(portName)}}
}

func serverEnv(c *v1alpha1.HoglakeCluster) []corev1.EnvVar {
	s := c.Spec
	pg := s.Postgres.CredentialsSecretRef.Name
	env := []corev1.EnvVar{
		value("HOGLAKE_INSTANCE_NAME", c.Name),
		value("HOGLAKE_JDBC_URL", s.Postgres.JDBCURL),
		fromSecret("HOGLAKE_DB_USER", pg, "username"),
		fromSecret("HOGLAKE_DB_PASSWORD", pg, "password"),
	}
	if s.S3.Endpoint != "" {
		env = append(env, value("HOGLAKE_S3_ENDPOINT", s.S3.Endpoint))
	}
	if s.S3.Region != "" {
		env = append(env, value("HOGLAKE_S3_REGION", s.S3.Region))
	}
	if s.S3.PathStyle != nil {
		env = append(env, value("HOGLAKE_S3_PATH_STYLE", strconv.FormatBool(*s.S3.PathStyle)))
	}
	if ref := s.S3.CredentialsSecretRef; ref != nil {
		env = append(env,
			fromSecret("HOGLAKE_S3_ACCESS_KEY", ref.Name, "accessKey"),
			fromSecret("HOGLAKE_S3_SECRET_KEY", ref.Name, "secretKey"))
	}
	if s.Auth.Mode == v1alpha1.AuthModeLocal {
		env = append(env,
			value("HOGLAKE_AUTH_MODE", "local"),
			fromSecret("HOGLAKE_AUTH_SIGNING_KEY", SigningKeySecretName(c), SigningKeyKey))
	} else {
		env = append(env, value("HOGLAKE_AUTH_MODE", "off"))
	}
	return append(env, s.Env...)
}

func deployment(c *v1alpha1.HoglakeCluster, name, comp string, replicas int32, pod corev1.PodSpec, annotations map[string]string) *appsv1.Deployment {
	pod.SecurityContext = &corev1.PodSecurityContext{RunAsNonRoot: new(true)}
	return &appsv1.Deployment{
		ObjectMeta: meta(c, name, comp),
		Spec: appsv1.DeploymentSpec{
			Replicas: new(replicas),
			Selector: &metav1.LabelSelector{MatchLabels: selector(c, comp)},
			Strategy: appsv1.DeploymentStrategy{
				Type:          appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{MaxUnavailable: new(intstr.FromInt32(0))},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels(c, comp), Annotations: annotations},
				Spec:       pod,
			},
		},
	}
}

func containerPorts() []corev1.ContainerPort {
	return []corev1.ContainerPort{{Name: portName, ContainerPort: port, Protocol: corev1.ProtocolTCP}}
}

// ServerDeployment runs the hoglake server. secretHash goes on the pod template,
// so a change to a referenced Secret rolls the pods.
func ServerDeployment(c *v1alpha1.HoglakeCluster, secretHash string) *appsv1.Deployment {
	return deployment(c, ServerName(c), "api", ptr.Deref(c.Spec.Replicas, 1), corev1.PodSpec{
		ServiceAccountName: c.Spec.ServiceAccountName,
		Containers: []corev1.Container{{
			Name:           "server",
			Image:          c.Spec.Image,
			Ports:          containerPorts(),
			Env:            serverEnv(c),
			LivenessProbe:  &corev1.Probe{ProbeHandler: httpGet("/livez")},
			ReadinessProbe: &corev1.Probe{ProbeHandler: httpGet("/healthz")},
			// Migrations run at boot, before the server listens: allow 5 minutes before liveness applies.
			StartupProbe: &corev1.Probe{ProbeHandler: httpGet("/livez"), PeriodSeconds: 5, FailureThreshold: 60},
		}},
	}, map[string]string{SecretHashAnnotation: secretHash})
}

// WebuiDeployment runs the hoglake console, pointed at the server.
func WebuiDeployment(c *v1alpha1.HoglakeCluster) *appsv1.Deployment {
	return deployment(c, WebuiName(c), "webui", 1, corev1.PodSpec{
		Containers: []corev1.Container{{
			Name:           "webui",
			Image:          c.Spec.Webui.Image,
			Ports:          containerPorts(),
			Env:            []corev1.EnvVar{value("HOGLAKE_API", ServerURL(c))},
			LivenessProbe:  &corev1.Probe{ProbeHandler: httpGet("/health")},
			ReadinessProbe: &corev1.Probe{ProbeHandler: httpGet("/health")},
		}},
	}, nil)
}

func service(c *v1alpha1.HoglakeCluster, name, comp string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: meta(c, name, comp),
		Spec: corev1.ServiceSpec{
			Selector: selector(c, comp),
			Ports: []corev1.ServicePort{{
				Name: portName, Port: port, TargetPort: intstr.FromString(portName), Protocol: corev1.ProtocolTCP,
			}},
		},
	}
}

// ServerService exposes the server on port 8080.
func ServerService(c *v1alpha1.HoglakeCluster) *corev1.Service {
	return service(c, ServerName(c), "api")
}

// WebuiService exposes the console on port 8080.
func WebuiService(c *v1alpha1.HoglakeCluster) *corev1.Service {
	return service(c, WebuiName(c), "webui")
}

// SigningKeySecret holds the Local signing key in HOGLAKE_AUTH_SIGNING_KEY's format.
func SigningKeySecret(c *v1alpha1.HoglakeCluster, encodedKey string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: meta(c, SigningKeySecretName(c), "api"),
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{SigningKeyKey: []byte(encodedKey)},
	}
}

// SecretHash is a short sha256 over the Secrets' names and data, independent
// of argument order.
func SecretHash(secrets ...*corev1.Secret) string {
	sorted := slices.SortedFunc(slices.Values(secrets), func(a, b *corev1.Secret) int {
		return cmp.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	h := sha256.New()
	for _, s := range sorted {
		_, _ = fmt.Fprintf(h, "%q\n", s.Namespace+"/"+s.Name)
		for _, k := range slices.Sorted(maps.Keys(s.Data)) {
			_, _ = fmt.Fprintf(h, "%q=%q\n", k, s.Data[k])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
