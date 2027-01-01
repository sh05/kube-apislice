package doctor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
)

// Status represents the outcome of a single preflight check.
type Status string

const (
	StatusPass Status = "pass"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

var requiredPlatformVAPs = []string{
	"apislice-routing-label-guard",
	"apislice-namespace-fencing",
	"apislice-workload-fencing",
	"apislice-platform-gc-guard",
	"apislice-state-guard",
}

const (
	previewSliceCRDName    = "previewslices.platform.apislice.sh05.dev"
	operatorDeploymentName = "apislice-operator"
	certManagerCRDName     = "certificates.cert-manager.io"
)

// Check holds the result of one diagnostic check.
type Check struct {
	Name        string `json:"name"`
	Status      Status `json:"status"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
}

// Report aggregates all preflight check results.
type Report struct {
	OK        bool      `json:"ok"`
	Checks    []Check   `json:"checks"`
	Timestamp time.Time `json:"timestamp"`
}

// Options configures doctor.Run. Clients may be nil to run offline checks only
// without touching ~/.kube/config.
type Options struct {
	SourceDir         string
	ControllerGenPath string
	CertIssuer        *config.CertIssuerRef
	PlatformNamespace string
	Clients           *kube.Clients
	LookPath          func(string) (string, error)
}

// Run executes offline prerequisite checks and, when Clients is provided,
// live cluster readiness checks for apislice.
func Run(ctx context.Context, opts Options) Report {
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	rep := Report{
		OK:        true,
		Timestamp: time.Now().UTC(),
	}
	add := func(c Check) {
		if c.Status == StatusFail {
			rep.OK = false
		}
		rep.Checks = append(rep.Checks, c)
	}

	// 1. target-config
	target, cfgErr := config.LoadTargetConfig(opts.SourceDir)
	if cfgErr != nil {
		add(Check{
			Name:        "target-config",
			Status:      StatusFail,
			Message:     fmt.Sprintf("failed to load target contract from %s: %v", opts.SourceDir, cfgErr),
			Remediation: "Create or fix apislice.yaml at the operator root (see schemas/apislice.schema.json).",
		})
	} else {
		add(Check{
			Name:    "target-config",
			Status:  StatusPass,
			Message: fmt.Sprintf("loaded %s (baseGroup=%s, crds=%d)", target.Name, target.BaseGroup, len(target.CRDs)),
		})
	}

	// 2. kustomize (or kubectl kustomize fallback)
	hasOverlay := target != nil && target.KustomizeOverlay() != ""
	if p, err := lookPath("kustomize"); err == nil {
		add(Check{Name: "kustomize", Status: StatusPass, Message: fmt.Sprintf("found kustomize at %s", p)})
	} else if p, err := lookPath("kubectl"); err == nil {
		add(Check{Name: "kustomize", Status: StatusPass, Message: fmt.Sprintf("kustomize not found; kubectl kustomize fallback available at %s", p)})
	} else if hasOverlay {
		add(Check{
			Name:        "kustomize",
			Status:      StatusFail,
			Message:     "neither kustomize nor kubectl found in PATH (required by configured Kustomize overlay)",
			Remediation: "Install kustomize v5+ or kubectl and ensure it is in PATH.",
		})
	} else {
		add(Check{
			Name:        "kustomize",
			Status:      StatusWarn,
			Message:     "neither kustomize nor kubectl found in PATH",
			Remediation: "Install kustomize v5+ if your target uses a Kustomize overlay.",
		})
	}

	// 3. controller-gen
	if cgPath, ok := findExecutable(opts.ControllerGenPath, filepath.Join("bin", "controller-gen"), lookPath); ok {
		add(Check{Name: "controller-gen", Status: StatusPass, Message: fmt.Sprintf("found controller-gen at %s", cgPath)})
	} else if target != nil && target.EffectiveRewriteStrategy() == config.RewriteStrategyManifestOnly {
		add(Check{Name: "controller-gen", Status: StatusPass, Message: "controller-gen not required (rewriteStrategy=manifest-only)"})
	} else {
		add(Check{
			Name:        "controller-gen",
			Status:      StatusWarn,
			Message:     "controller-gen not found (required for --mode=group API rewriting)",
			Remediation: "Run `make tools` or pass --controller-gen /path/to/controller-gen.",
		})
	}

	// 4. docker
	if p, err := lookPath("docker"); err == nil {
		add(Check{Name: "docker", Status: StatusPass, Message: fmt.Sprintf("found docker at %s", p)})
	} else {
		add(Check{
			Name:        "docker",
			Status:      StatusWarn,
			Message:     "docker not found in PATH (required unless --skip-build is used)",
			Remediation: "Install Docker or pass pre-built images with --skip-build.",
		})
	}

	if opts.Clients == nil {
		return rep
	}

	// 5. cluster-connectivity & Kubernetes >= 1.30 (ValidatingAdmissionPolicy v1 GA)
	if sv, err := opts.Clients.Kube.Discovery().ServerVersion(); err != nil {
		add(Check{
			Name:        "cluster-connectivity",
			Status:      StatusFail,
			Message:     fmt.Sprintf("unable to reach Kubernetes API server: %v", err),
			Remediation: "Verify --kubeconfig and --context point to a reachable cluster.",
		})
		return rep
	} else {
		maj, majErr := strconv.Atoi(strings.TrimSuffix(sv.Major, "+"))
		minStr := strings.TrimRight(strings.TrimSuffix(sv.Minor, "+"), "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-+")
		minVal, minErr := strconv.Atoi(minStr)
		if majErr == nil && minErr == nil && maj == 1 && minVal < 30 {
			add(Check{
				Name:        "cluster-connectivity",
				Status:      StatusFail,
				Message:     fmt.Sprintf("connected to Kubernetes %s (< 1.30; ValidatingAdmissionPolicy v1 requires >= 1.30)", sv.GitVersion),
				Remediation: "Upgrade the shared staging cluster to Kubernetes 1.30+ to support ValidatingAdmissionPolicy v1.",
			})
		} else {
			add(Check{
				Name:    "cluster-connectivity",
				Status:  StatusPass,
				Message: fmt.Sprintf("connected to Kubernetes %s", sv.GitVersion),
			})
		}
	}

	platNS := config.ResolvePlatformNamespace(opts.PlatformNamespace)

	// 6. platform-namespace
	if _, err := opts.Clients.Kube.CoreV1().Namespaces().Get(ctx, platNS, metav1.GetOptions{}); err != nil {
		add(Check{
			Name:        "platform-namespace",
			Status:      StatusFail,
			Message:     fmt.Sprintf("Namespace %s not accessible: %v", platNS, err),
			Remediation: "Install kube-apislice via Helm (`helm upgrade --install kube-apislice ./charts/kube-apislice --namespace " + platNS + " --create-namespace`).",
		})
	} else {
		add(Check{
			Name:    "platform-namespace",
			Status:  StatusPass,
			Message: fmt.Sprintf("Namespace %s exists", platNS),
		})
	}

	// 7. platform-vaps
	var missingVAPs []string
	for _, vapName := range requiredPlatformVAPs {
		if _, err := opts.Clients.Kube.AdmissionregistrationV1().ValidatingAdmissionPolicies().Get(ctx, vapName, metav1.GetOptions{}); err != nil {
			missingVAPs = append(missingVAPs, vapName)
		}
	}
	if len(missingVAPs) > 0 {
		add(Check{
			Name:        "platform-vaps",
			Status:      StatusFail,
			Message:     fmt.Sprintf("missing platform ValidatingAdmissionPolicy(s): %s", strings.Join(missingVAPs, ", ")),
			Remediation: "Install or upgrade the Helm chart (`helm upgrade --install kube-apislice ./charts/kube-apislice --namespace " + platNS + " --create-namespace`).",
		})
	} else {
		add(Check{
			Name:    "platform-vaps",
			Status:  StatusPass,
			Message: fmt.Sprintf("all %d platform ValidatingAdmissionPolicies are installed", len(requiredPlatformVAPs)),
		})
	}

	// 8. operator-crd (optional for CLI-only mode)
	if _, err := opts.Clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, previewSliceCRDName, metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			add(Check{
				Name:        "operator-crd",
				Status:      StatusWarn,
				Message:     fmt.Sprintf("CRD %s not installed (optional for CLI-only mode)", previewSliceCRDName),
				Remediation: "Run `kubectl apply -k deploy/operator` to enable PreviewSlice GitOps/Operator mode.",
			})
		} else {
			add(Check{
				Name:        "operator-crd",
				Status:      StatusWarn,
				Message:     fmt.Sprintf("unable to check CRD %s: %v", previewSliceCRDName, err),
				Remediation: "Verify RBAC permissions to read customresourcedefinitions.",
			})
		}
	} else {
		add(Check{
			Name:    "operator-crd",
			Status:  StatusPass,
			Message: fmt.Sprintf("CRD %s is installed", previewSliceCRDName),
		})
	}

	// 9. operator-deployment (optional for CLI-only mode)
	dep, err := opts.Clients.Kube.AppsV1().Deployments(platNS).Get(ctx, operatorDeploymentName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			add(Check{
				Name:        "operator-deployment",
				Status:      StatusWarn,
				Message:     fmt.Sprintf("Deployment %s/%s not installed (optional for CLI-only mode)", platNS, operatorDeploymentName),
				Remediation: "Run `kubectl apply -k deploy/operator` to enable PreviewSlice GitOps/Operator mode.",
			})
		} else {
			add(Check{
				Name:        "operator-deployment",
				Status:      StatusWarn,
				Message:     fmt.Sprintf("unable to check Deployment %s/%s: %v", platNS, operatorDeploymentName, err),
				Remediation: fmt.Sprintf("Verify RBAC permissions to read deployments in %s.", platNS),
			})
		}
	} else if dep.Status.AvailableReplicas < 1 {
		add(Check{
			Name:        "operator-deployment",
			Status:      StatusWarn,
			Message:     fmt.Sprintf("Deployment %s/%s has %d available replica(s)", platNS, operatorDeploymentName, dep.Status.AvailableReplicas),
			Remediation: fmt.Sprintf("Inspect pods in %s with `kubectl -n %s get pods`.", platNS, platNS),
		})
	} else {
		add(Check{
			Name:    "operator-deployment",
			Status:  StatusPass,
			Message: fmt.Sprintf("Deployment %s/%s is available (%d replica(s))", platNS, operatorDeploymentName, dep.Status.AvailableReplicas),
		})
	}

	// 10. cert-manager CRD (optional unless --cert-issuer is specified)
	if _, err := opts.Clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, certManagerCRDName, metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			status := StatusWarn
			msg := fmt.Sprintf("CRD %s not installed (optional unless using --cert-issuer)", certManagerCRDName)
			if opts.CertIssuer != nil {
				status = StatusFail
				msg = fmt.Sprintf("CRD %s not installed (required by --cert-issuer)", certManagerCRDName)
			}
			add(Check{
				Name:        "cert-manager-crd",
				Status:      status,
				Message:     msg,
				Remediation: "Install cert-manager CRDs and controller, or omit --cert-issuer to use self-signed TLS.",
			})
		} else {
			status := StatusWarn
			if opts.CertIssuer != nil {
				status = StatusFail
			}
			add(Check{
				Name:        "cert-manager-crd",
				Status:      status,
				Message:     fmt.Sprintf("unable to check CRD %s: %v", certManagerCRDName, err),
				Remediation: "Verify RBAC permissions to read customresourcedefinitions.",
			})
		}
	} else {
		add(Check{
			Name:    "cert-manager-crd",
			Status:  StatusPass,
			Message: fmt.Sprintf("CRD %s is installed", certManagerCRDName),
		})
	}

	// 11. cert-manager ClusterIssuer check when --cert-issuer is provided.
	if opts.CertIssuer != nil {
		if err := config.ValidateCertIssuerRef(opts.CertIssuer); err != nil {
			add(Check{
				Name:        "cert-manager-issuer",
				Status:      StatusFail,
				Message:     fmt.Sprintf("invalid --cert-issuer: %v", err),
				Remediation: "Use --cert-issuer ClusterIssuer/<name> (or bare <name>). Namespaced Issuer cannot be referenced across dynamic slice namespaces.",
			})
		} else {
			norm := opts.CertIssuer.Normalized()
			gvr := schema.GroupVersionResource{Group: norm.Group, Version: "v1", Resource: "clusterissuers"}
			issuerObj, issuerErr := opts.Clients.Dynamic.Resource(gvr).Get(ctx, norm.Name, metav1.GetOptions{})
			if issuerErr != nil {
				add(Check{
					Name:        "cert-manager-issuer",
					Status:      StatusFail,
					Message:     fmt.Sprintf("%s not accessible: %v", norm.String(), issuerErr),
					Remediation: fmt.Sprintf("Create %s before applying slices.", norm.String()),
				})
			} else {
				conds, _, _ := unstructured.NestedSlice(issuerObj.Object, "status", "conditions")
				readyStatus := ""
				readyMsg := ""
				for _, raw := range conds {
					m, ok := raw.(map[string]any)
					if !ok {
						continue
					}
					if t, _ := m["type"].(string); t == "Ready" {
						readyStatus, _ = m["status"].(string)
						readyMsg, _ = m["message"].(string)
						break
					}
				}
				switch readyStatus {
				case "True":
					add(Check{
						Name:    "cert-manager-issuer",
						Status:  StatusPass,
						Message: fmt.Sprintf("%s is present and ready", norm.String()),
					})
				case "False":
					add(Check{
						Name:        "cert-manager-issuer",
						Status:      StatusFail,
						Message:     fmt.Sprintf("%s is not Ready: %s", norm.String(), readyMsg),
						Remediation: "Inspect cert-manager controller logs and issuer conditions.",
					})
				default:
					statusText := readyStatus
					if statusText == "" {
						statusText = "missing"
					}
					add(Check{
						Name:        "cert-manager-issuer",
						Status:      StatusWarn,
						Message:     fmt.Sprintf("%s Ready condition is %s: %s", norm.String(), statusText, readyMsg),
						Remediation: "Wait for cert-manager to reconcile the ClusterIssuer or inspect cert-manager logs.",
					})
				}
			}
		}
	}

	return rep
}

func findExecutable(explicit, localCandidate string, lookPath func(string) (string, error)) (string, bool) {
	for _, candidate := range []string{explicit, localCandidate} {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, true
		}
	}
	if p, err := lookPath("controller-gen"); err == nil {
		return p, true
	}
	return "", false
}

// FormatText formats a Report for terminal output.
func FormatText(rep Report) string {
	var b strings.Builder
	overall := "OK"
	if !rep.OK {
		overall = "FAILED"
	}
	fmt.Fprintf(&b, "apislice doctor: %s\n", overall)
	for _, c := range rep.Checks {
		fmt.Fprintf(&b, "  [%s] %s: %s\n", strings.ToUpper(string(c.Status)), c.Name, c.Message)
		if c.Remediation != "" && c.Status != StatusPass {
			fmt.Fprintf(&b, "         hint: %s\n", c.Remediation)
		}
	}
	return b.String()
}

// FormatMarkdown formats a Report as a Markdown summary table.
func FormatMarkdown(rep Report) string {
	var b strings.Builder
	overall := "PASS"
	if !rep.OK {
		overall = "FAIL"
	}
	fmt.Fprintf(&b, "### `apislice doctor` — **%s**\n\n", overall)
	b.WriteString("| Check | Status | Details | Remediation |\n")
	b.WriteString("| --- | --- | --- | --- |\n")
	for _, c := range rep.Checks {
		rem := c.Remediation
		if c.Status == StatusPass || rem == "" {
			rem = "-"
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n", c.Name, c.Status, c.Message, rem)
	}
	return b.String()
}
