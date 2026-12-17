//go:build e2e
// +build e2e

/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/TomBurdge/hoglake-operator/test/utils"
)

// namespace where the project is deployed in
const namespace = "hoglake-operator-system"

// serviceAccountName created for the project
const serviceAccountName = "hoglake-operator-controller-manager"

// metricsServiceName is the name of the metrics service of the project
const metricsServiceName = "hoglake-operator-controller-manager-metrics-service"

// metricsRoleBindingName is the name of the RBAC that will be created to allow get the metrics data
const metricsRoleBindingName = "hoglake-operator-metrics-binding"

var _ = Describe("Manager", Ordered, func() {
	var controllerPodName string

	// Before running the tests, set up the environment by creating the namespace,
	// enforce the restricted security policy to the namespace, installing CRDs,
	// and deploying the controller.
	BeforeAll(func() {
		By("creating manager namespace")
		cmd := exec.Command("kubectl", "create", "ns", namespace)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to create namespace")

		By("labeling the namespace to enforce the restricted security policy")
		cmd = exec.Command("kubectl", "label", "--overwrite", "ns", namespace,
			"pod-security.kubernetes.io/enforce=restricted")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to label namespace with restricted policy")

		By("installing CRDs")
		cmd = exec.Command("make", "install")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to install CRDs")

		By("deploying the controller-manager")
		cmd = exec.Command("make", "deploy", fmt.Sprintf("IMG=%s", managerImage))
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to deploy the controller-manager")
	})

	// After all tests have been executed, clean up by undeploying the controller, uninstalling CRDs,
	// and deleting the namespace.
	AfterAll(func() {
		By("cleaning up the curl pod for metrics")
		cmd := exec.Command("kubectl", "delete", "pod", "curl-metrics", "-n", namespace)
		_, _ = utils.Run(cmd)

		By("undeploying the controller-manager")
		cmd = exec.Command("make", "undeploy")
		_, _ = utils.Run(cmd)

		By("uninstalling CRDs")
		cmd = exec.Command("make", "uninstall")
		_, _ = utils.Run(cmd)

		By("removing manager namespace")
		cmd = exec.Command("kubectl", "delete", "ns", namespace)
		_, _ = utils.Run(cmd)
	})

	// After each test, check for failures and collect logs, events,
	// and pod descriptions for debugging.
	AfterEach(func() {
		specReport := CurrentSpecReport()
		if specReport.Failed() {
			By("Fetching controller manager pod logs")
			cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
			controllerLogs, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Controller logs:\n %s", controllerLogs)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Controller logs: %s", err)
			}

			By("Fetching Kubernetes events")
			cmd = exec.Command("kubectl", "get", "events", "-n", namespace, "--sort-by=.lastTimestamp")
			eventsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Kubernetes events:\n%s", eventsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Kubernetes events: %s", err)
			}

			By("Fetching curl-metrics logs")
			cmd = exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
			metricsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Metrics logs:\n %s", metricsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get curl-metrics logs: %s", err)
			}

			By("Fetching controller manager pod description")
			cmd = exec.Command("kubectl", "describe", "pod", controllerPodName, "-n", namespace)
			podDescription, err := utils.Run(cmd)
			if err == nil {
				fmt.Println("Pod description:\n", podDescription)
			} else {
				fmt.Println("Failed to describe controller pod")
			}
		}
	})

	SetDefaultEventuallyTimeout(2 * time.Minute)
	SetDefaultEventuallyPollingInterval(time.Second)

	Context("Manager", func() {
		It("should run successfully", func() {
			By("validating that the controller-manager pod is running as expected")
			verifyControllerUp := func(g Gomega) {
				By("getting the name of the controller-manager pod")
				cmd := exec.Command("kubectl", "get",
					"pods", "-l", "control-plane=controller-manager",
					"-o", "go-template={{ range .items }}"+
						"{{ if not .metadata.deletionTimestamp }}"+
						"{{ .metadata.name }}"+
						"{{ \"\\n\" }}{{ end }}{{ end }}",
					"-n", namespace,
				)

				podOutput, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred(), "Failed to retrieve controller-manager pod information")
				podNames := utils.GetNonEmptyLines(podOutput)
				g.Expect(podNames).To(HaveLen(1), "expected 1 controller pod running")
				controllerPodName = podNames[0]
				g.Expect(controllerPodName).To(ContainSubstring("controller-manager"))

				By("validating the pod's status")
				cmd = exec.Command("kubectl", "get",
					"pods", controllerPodName, "-o", "jsonpath={.status.phase}",
					"-n", namespace,
				)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Running"), "Incorrect controller-manager pod status")
			}
			Eventually(verifyControllerUp).Should(Succeed())
		})

		It("should ensure the metrics endpoint is serving metrics", func() {
			By("creating a ClusterRoleBinding for the service account to allow access to metrics")
			cmd := exec.Command("kubectl", "create", "clusterrolebinding", metricsRoleBindingName,
				"--clusterrole=hoglake-operator-metrics-reader",
				fmt.Sprintf("--serviceaccount=%s:%s", namespace, serviceAccountName),
			)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create ClusterRoleBinding")

			By("validating that the metrics service is available")
			cmd = exec.Command("kubectl", "get", "service", metricsServiceName, "-n", namespace)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Metrics service should exist")

			By("getting the service account token")
			token, err := serviceAccountToken()
			Expect(err).NotTo(HaveOccurred())
			Expect(token).NotTo(BeEmpty())

			By("ensuring the controller pod is ready")
			verifyControllerPodReady := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pod", controllerPodName, "-n", namespace,
					"-o", "jsonpath={.status.conditions[?(@.type=='Ready')].status}")
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("True"), "Controller pod not ready")
			}
			Eventually(verifyControllerPodReady, 3*time.Minute, time.Second).Should(Succeed())

			By("verifying that the controller manager is serving the metrics server")
			verifyMetricsServerStarted := func(g Gomega) {
				cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(ContainSubstring("Serving metrics server"),
					"Metrics server not yet started")
			}
			Eventually(verifyMetricsServerStarted, 3*time.Minute, time.Second).Should(Succeed())

			// +kubebuilder:scaffold:e2e-metrics-webhooks-readiness

			By("creating the curl-metrics pod to access the metrics endpoint")
			cmd = exec.Command("kubectl", "run", "curl-metrics", "--restart=Never",
				"--namespace", namespace,
				"--image=curlimages/curl:latest",
				"--overrides",
				fmt.Sprintf(`{
					"spec": {
						"containers": [{
							"name": "curl",
							"image": "curlimages/curl:latest",
							"command": ["/bin/sh", "-c"],
							"args": [
								"for i in $(seq 1 30); do curl -v -k -H 'Authorization: Bearer %s' https://%s.%s.svc.cluster.local:8443/metrics && exit 0 || sleep 2; done; exit 1"
							],
							"securityContext": {
								"readOnlyRootFilesystem": true,
								"allowPrivilegeEscalation": false,
								"capabilities": {
									"drop": ["ALL"]
								},
								"runAsNonRoot": true,
								"runAsUser": 1000,
								"seccompProfile": {
									"type": "RuntimeDefault"
								}
							}
						}],
						"serviceAccountName": "%s"
					}
				}`, token, metricsServiceName, namespace, serviceAccountName))
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create curl-metrics pod")

			By("waiting for the curl-metrics pod to complete.")
			verifyCurlUp := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pods", "curl-metrics",
					"-o", "jsonpath={.status.phase}",
					"-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Succeeded"), "curl pod in wrong status")
			}
			Eventually(verifyCurlUp, 5*time.Minute).Should(Succeed())

			By("getting the metrics by checking curl-metrics logs")
			verifyMetricsAvailable := func(g Gomega) {
				metricsOutput, err := getMetricsOutput()
				g.Expect(err).NotTo(HaveOccurred(), "Failed to retrieve logs from curl pod")
				g.Expect(metricsOutput).NotTo(BeEmpty())
				g.Expect(metricsOutput).To(ContainSubstring("< HTTP/1.1 200 OK"))
			}
			Eventually(verifyMetricsAvailable, 2*time.Minute).Should(Succeed())
		})

		// +kubebuilder:scaffold:e2e-webhooks-checks

		// TODO: Customize the e2e test suite with scenarios specific to your project.
		// Consider applying sample/CR(s) and check their status and/or verifying
		// the reconciliation by using the metrics, i.e.:
		// metricsOutput, err := getMetricsOutput()
		// Expect(err).NotTo(HaveOccurred(), "Failed to retrieve logs from curl pod")
		// Expect(metricsOutput).To(ContainSubstring(
		//    fmt.Sprintf(`controller_runtime_reconcile_total{controller="%s",result="success"} 1`,
		//    strings.ToLower(<Kind>),
		// ))
	})

	Context("hoglake", func() {
		BeforeAll(func() {
			_, err := kubectl("create", "ns", e2eNamespace)
			Expect(err).NotTo(HaveOccurred())
		})

		AfterAll(func() {
			_, _ = kubectl("delete", "ns", e2eNamespace, "--wait=false")
		})

		AfterEach(func() {
			if !CurrentSpecReport().Failed() {
				return
			}
			for _, args := range [][]string{
				{"get", "all,hoglakeclusters,hoglakecatalogs,jobs", "-o", "wide"},
				{"describe", "hoglakeclusters,hoglakecatalogs"},
				{"logs", "deploy/lake-api", "--tail=200"},
				{"get", "events", "--sort-by=.lastTimestamp"},
			} {
				out, _ := kubectl(append(args, "-n", e2eNamespace)...)
				_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %v:\n%s\n", args, out)
			}
		})

		It("runs a cluster with auth Disabled", func() {
			apply(fixture("postgres.yaml"))
			apply(fixture("s3.yaml"))
			apply(fixture("s3-bucket.yaml"))
			_, err := kubectl("wait", "--for=condition=complete", "job/s3-bucket", "-n", e2eNamespace, "--timeout=5m")
			Expect(err).NotTo(HaveOccurred())

			apply(fixture("cluster.yaml"))
			Eventually(get("hoglakecluster", "lake", readyStatus), 10*time.Minute, 5*time.Second).Should(Equal("True"))
			Eventually(get("hoglakecluster", "lake", "{.status.version}")).ShouldNot(BeEmpty())
		})

		It("creates the catalog in hoglake", func() {
			apply(fixture("catalog.yaml"))
			Eventually(get("hoglakecatalog", "demo", readyReason)).Should(Equal("Synced"))

			_, err := kubectl("run", "curl", "-n", e2eNamespace, "--image=curlimages/curl", "--restart=Never",
				"--command", "--", "sleep", "3600")
			Expect(err).NotTo(HaveOccurred())
			_, err = kubectl("wait", "--for=condition=Ready", "pod/curl", "-n", e2eNamespace, "--timeout=3m")
			Expect(err).NotTo(HaveOccurred())

			status, body := callAPI("/v1/catalogs/demo", "")
			Expect(status).To(Equal("200"), body)
			Expect(dataPath(body)).To(Equal("s3://hoglake/demo/"))
		})

		It("leaves the catalog in hoglake when the object is deleted, and adopts it again", func() {
			_, err := kubectl("delete", "-n", e2eNamespace, "-f", fixture("catalog.yaml"))
			Expect(err).NotTo(HaveOccurred())
			status, body := callAPI("/v1/catalogs/demo", "")
			Expect(status).To(Equal("200"), body)

			apply(fixture("catalog.yaml"))
			Eventually(get("hoglakecatalog", "demo", readyReason)).Should(Equal("Synced"))
		})

		It("switches the cluster to Local and signs the operator's requests", func() {
			_, err := kubectl("patch", "hoglakecluster", "lake", "-n", e2eNamespace, "--type=merge",
				"-p", `{"spec":{"auth":{"mode":"Local"}}}`)
			Expect(err).NotTo(HaveOccurred())
			authMode := `{.spec.template.spec.containers[0].env[?(@.name=="HOGLAKE_AUTH_MODE")].value}`
			Eventually(get("deployment", "lake-api", authMode)).Should(Equal("local"))
			_, err = kubectl("rollout", "status", "deploy/lake-api", "-n", e2eNamespace, "--timeout=10m")
			Expect(err).NotTo(HaveOccurred())
			Eventually(get("hoglakecluster", "lake", readyStatus)).Should(Equal("True"))

			token, err := kubectl("exec", "deploy/lake-api", "-n", e2eNamespace, "--",
				"/app/bin/hoglake-server", "token", "mint", "--operator")
			Expect(err).NotTo(HaveOccurred())
			token = lastLine(token)

			// Right after the rollout the old pod may still be in the Service while it shuts down.
			Eventually(statusOf("/v1/catalogs/demo", "")).Should(Equal("401"))
			Eventually(statusOf("/v1/catalogs/demo", token)).Should(Equal("200"))

			cmd := exec.Command("kubectl", "apply", "-n", e2eNamespace, "-f", "-")
			cmd.Stdin = strings.NewReader(`
apiVersion: hoglake.tomburdge.github.io/v1alpha1
kind: HoglakeCatalog
metadata: {name: demo2}
spec:
  clusterRef: {name: lake}
  dataPath: s3://hoglake/demo2/
`)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred())
			Eventually(get("hoglakecatalog", "demo2", readyReason)).Should(Equal("Synced"))
		})
	})
})

const (
	e2eNamespace = "hoglake-e2e"
	apiURL       = "http://lake-api.hoglake-e2e.svc.cluster.local:8080"
	readyStatus  = `{.status.conditions[?(@.type=="Ready")].status}`
	readyReason  = `{.status.conditions[?(@.type=="Ready")].reason}`
)

func kubectl(args ...string) (string, error) { return utils.Run(exec.Command("kubectl", args...)) }

func fixture(name string) string { return filepath.Join("test", "e2e", "fixtures", name) }

func apply(path string) {
	_, err := kubectl("apply", "-n", e2eNamespace, "-f", path)
	Expect(err).NotTo(HaveOccurred())
}

// get returns a function for Eventually that reads a jsonpath of an object in the e2e namespace.
func get(kind, name, jsonpath string) func() string {
	return func() string {
		out, _ := kubectl("get", kind, name, "-n", e2eNamespace, "-o", "jsonpath="+jsonpath)
		return out
	}
}

// callAPI calls the hoglake API from the curl pod and returns the HTTP status
// and body. The status is 000 when curl could not connect.
func callAPI(path, token string) (status, body string) {
	args := []string{"exec", "curl", "-n", e2eNamespace, "--", "curl", "-s", "-w", "\nHTTP_STATUS=%{http_code}\n"}
	if token != "" {
		args = append(args, "-H", "Authorization: Bearer "+token)
	}
	out, _ := kubectl(append(args, apiURL+path)...) // curl exits non-zero when it cannot connect
	body, rest, found := strings.Cut(out, "\nHTTP_STATUS=")
	if !found || len(rest) < 3 {
		return "000", out
	}
	return rest[:3], body
}

// statusOf returns a function for Eventually that calls the API and returns the HTTP status.
func statusOf(path, token string) func() string {
	return func() string {
		status, _ := callAPI(path, token)
		return status
	}
}

func dataPath(catalogJSON string) string {
	var c struct {
		DataPath string `json:"data_path"`
	}
	Expect(json.Unmarshal([]byte(catalogJSON), &c)).To(Succeed(), catalogJSON)
	return c.DataPath
}

func lastLine(s string) string {
	lines := utils.GetNonEmptyLines(s)
	Expect(lines).NotTo(BeEmpty())
	return strings.TrimSpace(lines[len(lines)-1])
}

// serviceAccountToken returns a token for the specified service account in the given namespace.
// It uses the Kubernetes TokenRequest API to generate a token by directly sending a request
// and parsing the resulting token from the API response.
func serviceAccountToken() (string, error) {
	const tokenRequestRawString = `{
		"apiVersion": "authentication.k8s.io/v1",
		"kind": "TokenRequest"
	}`

	By("creating temporary file to store the token request")
	secretName := fmt.Sprintf("%s-token-request", serviceAccountName)
	tokenRequestFile := filepath.Join("/tmp", secretName)
	err := os.WriteFile(tokenRequestFile, []byte(tokenRequestRawString), os.FileMode(0o644))
	if err != nil {
		return "", err
	}

	var out string
	verifyTokenCreation := func(g Gomega) {
		By("executing kubectl command to create the token")
		cmd := exec.Command("kubectl", "create", "--raw", fmt.Sprintf(
			"/api/v1/namespaces/%s/serviceaccounts/%s/token",
			namespace,
			serviceAccountName,
		), "-f", tokenRequestFile)

		output, err := cmd.CombinedOutput()
		g.Expect(err).NotTo(HaveOccurred())

		By("parsing the JSON output to extract the token")
		var token tokenRequest
		err = json.Unmarshal(output, &token)
		g.Expect(err).NotTo(HaveOccurred())

		out = token.Status.Token
	}
	Eventually(verifyTokenCreation).Should(Succeed())

	return out, err
}

// getMetricsOutput retrieves and returns the logs from the curl pod used to access the metrics endpoint.
func getMetricsOutput() (string, error) {
	By("getting the curl-metrics logs")
	cmd := exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
	return utils.Run(cmd)
}

// tokenRequest is a simplified representation of the Kubernetes TokenRequest API response,
// containing only the token field that we need to extract.
type tokenRequest struct {
	Status struct {
		Token string `json:"token"`
	} `json:"status"`
}
