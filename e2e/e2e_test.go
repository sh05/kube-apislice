//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/build"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/state"
)

const (
	baseGroup   = "workloads.example.io"
	apiVersion  = "v1alpha1"
	kindName    = "AppWorkload"
	pluralName  = "appworkloads"
	mainAlpha   = "team-alpha"
	mainBeta    = "team-beta"
	prAGroup    = "pr-a.workloads.example.io"
	prBGroup    = "pr-b.workloads.example.io"
	prASys      = "as-pr-a-system"
	prAAlpha    = "as-pr-a-team-alpha"
	prABeta     = "as-pr-a-team-beta"
	prAGamma    = "as-pr-a-team-gamma"
	prBSys      = "as-pr-b-system"
	prBAlpha    = "as-pr-b-team-alpha"
	prBBeta     = "as-pr-b-team-beta"
	demoImage   = "example.local/demo-app:v1"
	stagingImg  = "example.local/staging-policy-controller:v1"
	mainOpImage = "example.local/app-operator:main"
	prAOpImage  = "example.local/app-operator:pr-a"
	prBOpImage  = "example.local/app-operator:pr-b"
)

func TestAPISliceMultiTenantE2E(t *testing.T) {
	kubeconfig := os.Getenv("APISLICE_KUBECONFIG")
	kubeContext := os.Getenv("APISLICE_CONTEXT")
	kindCluster := os.Getenv("APISLICE_KIND_CLUSTER")
	if kubeconfig == "" || kubeContext == "" || kindCluster == "" {
		t.Fatal("APISLICE_KUBECONFIG, APISLICE_CONTEXT, and APISLICE_KIND_CLUSTER must be set")
	}
	if kubeContext != "kind-"+kindCluster {
		t.Fatalf("refusing to run E2E against unexpected context %q (expected kind-%s)", kubeContext, kindCluster)
	}

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	cliBin := filepath.Join(repoRoot, "bin", "apislice")
	cgBin := filepath.Join(repoRoot, "bin", "controller-gen")
	srcOperator := filepath.Join(repoRoot, "examples", "app-operator")
	ctx := t.Context()

	clients, err := kube.NewClients(kubeconfig, kubeContext)
	if err != nil {
		t.Fatalf("kube.NewClients: %v", err)
	}

	// Build and load base images into kind.
	t.Log("Building and loading demo-app, staging-policy-controller, and main app-operator images...")
	demoDir := filepath.Join(repoRoot, "e2e", "fixtures", "demo-app")
	if err := build.BuildAndLoad(ctx, build.ImageOptions{
		WorkDir:     demoDir,
		MainPkg:     ".",
		BinaryRel:   "demo-app",
		Dockerfile:  "Dockerfile",
		Image:       demoImage,
		KindCluster: kindCluster,
	}); err != nil {
		t.Fatalf("build demo-app: %v", err)
	}
	_ = os.Remove(filepath.Join(demoDir, "demo-app"))
	if err := buildStagingController(ctx, repoRoot, stagingImg, kindCluster); err != nil {
		t.Fatalf("build staging-policy-controller: %v", err)
	}
	if err := build.BuildAndLoad(ctx, build.ImageOptions{
		WorkDir:     srcOperator,
		Image:       mainOpImage,
		KindCluster: kindCluster,
	}); err != nil {
		t.Fatalf("build main app-operator: %v", err)
	}

	// Deploy shared staging infrastructure and platform admission guardrails.
	for _, f := range []string{
		"deploy/staging/platform-namespace.yaml",
		"deploy/staging/staging-vap.yaml",
		"deploy/staging/staging-policy-controller.yaml",
	} {
		runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext, "apply", "-f", f)
	}
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"-n", "staging-system", "rollout", "status", "deployment/staging-policy-controller", "--timeout=120s")

	// Deploy multi-tenant main operator (app-system -> team-alpha, team-beta).
	target, err := config.LoadTargetConfig(srcOperator)
	if err != nil {
		t.Fatalf("LoadTargetConfig: %v", err)
	}
	mainTLS, err := certs.GenerateWebhookTLS(config.WebhookServiceName, "app-system")
	if err != nil {
		t.Fatalf("GenerateWebhookTLS main: %v", err)
	}
	mainBundle, err := manifest.BuildMainBundle(srcOperator, target, mainOpImage, mainTLS)
	if err != nil {
		t.Fatalf("BuildMainBundle: %v", err)
	}
	if err := kube.Apply(ctx, clients, mainBundle, nil); err != nil {
		t.Fatalf("apply main bundle: %v", err)
	}
	mainRec := &state.PreviewRecord{
		PreviewID:        "main",
		BaseGroup:        baseGroup,
		TargetGroup:      baseGroup,
		Version:          apiVersion,
		Kind:             kindName,
		Plural:           pluralName,
		SystemNamespace:  "app-system",
		TenantNamespaces: []string{mainAlpha, mainBeta},
		OwnedResources:   state.OwnedResources{CRD: config.PreviewCRDName(pluralName, baseGroup), Deployment: config.OperatorDeploymentName, Service: config.WebhookServiceName},
	}
	if err := kube.Wait(ctx, clients, mainRec, 120*time.Second); err != nil {
		t.Fatalf("wait main ready: %v", err)
	}

	// Snapshot main CRD resourceVersion + spec.
	mainCRDName := config.PreviewCRDName(pluralName, baseGroup)
	mainCRDOrig, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, mainCRDName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get main CRD: %v", err)
	}
	origSpecJSON, err := json.Marshal(mainCRDOrig.Spec)
	if err != nil {
		t.Fatal(err)
	}
	origRV := mainCRDOrig.ResourceVersion

	// =========================================================================
	// PROOF #1: Rewrite, audit, guardrails, ApplySet prune, RBAC & VAP fencing
	// =========================================================================
	t.Log("=== PROOF #1: Multi-tenant deploy, ApplySet prune, RBAC & VAP fencing ===")
	tmp := t.TempDir()
	prASrc := filepath.Join(tmp, "pr-a")
	prBSrc := filepath.Join(tmp, "pr-b")
	copyDir(t, srcOperator, prASrc)
	copyDir(t, srcOperator, prBSrc)
	runCmd(t, prASrc, "git", "apply", filepath.Join(repoRoot, "e2e", "fixtures", "pr-a.patch"))
	runCmd(t, prBSrc, "git", "apply", filepath.Join(repoRoot, "e2e", "fixtures", "pr-b.patch"))

	// Initial apply of PR-A with 3 tenant namespaces (alpha, beta, gamma).
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-a", "--source", prASrc, "--image", prAOpImage,
		"--tenant-namespaces", "team-alpha,team-beta,team-gamma",
		"--kind-cluster", kindCluster, "--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait",
		"--id", "pr-a", "--timeout", "180s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	if _, err := clients.Kube.CoreV1().Namespaces().Get(ctx, prAGamma, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected %s to exist before ApplySet prune: %v", prAGamma, err)
	}

	// Re-apply PR-A with gamma removed -> KEP-3659 ApplySet pruning removes as-pr-a-team-gamma!
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-a", "--source", prASrc, "--image", prAOpImage,
		"--tenant-namespaces", "team-alpha,team-beta",
		"--skip-build", "--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait",
		"--id", "pr-a", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	assertNotFound("pruned tenant namespace "+prAGamma, func() error {
		_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, prAGamma, metav1.GetOptions{})
		return e
	}, t)

	// Verify KEP-3659 ApplySet parent metadata on apislice-system/apislice-pr-a.
	parentCM, err := clients.Kube.CoreV1().ConfigMaps(config.PlatformNamespace).Get(ctx, config.PreviewRecordName("pr-a"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get ApplySet parent ConfigMap: %v", err)
	}
	if !strings.HasPrefix(parentCM.Labels[applyset.LabelID], "applyset-") {
		t.Fatalf("missing KEP-3659 ApplySet parent label: %v", parentCM.Labels)
	}
	for _, annKey := range []string{applyset.AnnotationTooling, applyset.AnnotationContainsGroupKinds, applyset.AnnotationAdditionalNamespaces} {
		if parentCM.Annotations[annKey] == "" {
			t.Fatalf("missing KEP-3659 annotation %s: %v", annKey, parentCM.Annotations)
		}
	}

	// Deploy PR-B with 2 tenant namespaces (alpha, beta).
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-b", "--source", prBSrc, "--image", prBOpImage,
		"--tenant-namespaces", "team-alpha,team-beta",
		"--kind-cluster", kindCluster, "--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait",
		"--id", "pr-b", "--timeout", "180s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)

	// Verify RBAC denials via SubjectAccessReview.
	prAUser := "system:serviceaccount:" + prASys + ":" + config.OperatorServiceAccountName
	deniedChecks := []authorizationv1.ResourceAttributes{
		{Verb: "create", Group: "apiextensions.k8s.io", Resource: "customresourcedefinitions"},
		{Verb: "create", Group: "admissionregistration.k8s.io", Resource: "validatingwebhookconfigurations"},
		{Verb: "get", Group: "", Resource: "secrets", Namespace: prASys},
		{Verb: "list", Group: baseGroup, Resource: pluralName},
		{Verb: "create", Group: baseGroup, Resource: pluralName, Namespace: mainAlpha},
	}
	for _, ra := range deniedChecks {
		sar, err := clients.Kube.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
			Spec: authorizationv1.SubjectAccessReviewSpec{
				User:               prAUser,
				ResourceAttributes: &ra,
			},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("SubjectAccessReview %+v: %v", ra, err)
		}
		if sar.Status.Allowed {
			t.Fatalf("SECURITY VIOLATION: %s was unexpectedly allowed %+v", prAUser, ra)
		}
	}

	// Verify VAP fencing via real impersonation of PR-A controller SA + non-platform editor SA.
	verifyControllerFencingVAPs(t, ctx, clients, prAUser)
	verifyRoutingLabelVAP(t, ctx, clients)

	// =========================================================================
	// PROOF #2: Concurrent multi-tenant CRs + controller-created runtime namespaces
	// =========================================================================
	t.Log("=== PROOF #2: Multi-tenant CRs, controller-created runtime namespaces & validation matrix ===")
	assertMainCRDUnchanged(t, ctx, clients, mainCRDName, origRV, origSpecJSON)

	// Identical logical runtimeNamespace "payments-rt" across main, PR-A, and PR-B!
	createCR(t, ctx, clients, baseGroup, mainAlpha, "pay", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "runtimeNamespace": "payments-rt"}, nil)
	createCR(t, ctx, clients, prAGroup, prAAlpha, "pay", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "runtimeNamespace": "payments-rt"}, nil)
	createCR(t, ctx, clients, prBGroup, prBAlpha, "pay", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "runtimeNamespace": "payments-rt"}, nil)
	// Second tenant namespace (team-beta) on PR-A with auto-derived runtime namespace!
	createCR(t, ctx, clients, prAGroup, prABeta, "billing", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging"}, nil)

	waitCRStatus(t, ctx, clients, baseGroup, mainAlpha, "pay", "Ready", "main", baseGroup, "payments-rt", 60*time.Second)
	waitCRStatus(t, ctx, clients, prAGroup, prAAlpha, "pay", "Ready", "pr-a", prAGroup, "as-pr-a-payments-rt", 60*time.Second)
	waitCRStatus(t, ctx, clients, prBGroup, prBAlpha, "pay", "Ready", "pr-b", prBGroup, "as-pr-b-payments-rt", 60*time.Second)
	waitCRStatus(t, ctx, clients, prAGroup, prABeta, "billing", "Ready", "pr-a", prAGroup, "as-pr-a-rt-team-beta-billing", 60*time.Second)

	// Assert each runtime namespace contains ResourceQuota, Deployment, and Service.
	for _, rt := range []struct {
		ns   string
		name string
	}{
		{"payments-rt", "pay"},
		{"as-pr-a-payments-rt", "pay"},
		{"as-pr-b-payments-rt", "pay"},
		{"as-pr-a-rt-team-beta-billing", "billing"},
	} {
		assertRuntimeResourcesExist(t, ctx, clients, rt.ns, rt.name)
	}

	// Validation matrix spanning BOTH team-alpha and team-beta tenant namespaces.
	matrix := []struct {
		desc       string
		group      string
		ns         string
		spec       map[string]any
		wantAllow  bool
		wantSubstr string
	}{
		{"replicas=5 main alpha allowed", baseGroup, mainAlpha, map[string]any{"image": demoImage, "replicas": 5, "port": 8080, "tier": "staging"}, true, ""},
		{"replicas=5 pr-a alpha schema denied", prAGroup, prAAlpha, map[string]any{"image": demoImage, "replicas": 5, "port": 8080, "tier": "staging"}, false, "less than or equal to 3"},
		{"replicas=5 pr-a beta schema denied", prAGroup, prABeta, map[string]any{"image": demoImage, "replicas": 5, "port": 8080, "tier": "staging"}, false, "less than or equal to 3"},
		{"replicas=5 pr-b beta allowed", prBGroup, prBBeta, map[string]any{"image": demoImage, "replicas": 5, "port": 8080, "tier": "staging"}, true, ""},
		{"port=80 main beta allowed", baseGroup, mainBeta, map[string]any{"image": demoImage, "replicas": 2, "port": 80, "tier": "staging"}, true, ""},
		{"port=80 pr-a beta webhook denied", prAGroup, prABeta, map[string]any{"image": demoImage, "replicas": 2, "port": 80, "tier": "staging"}, false, "PR-A"},
		{"port=80 pr-b alpha allowed", prBGroup, prBAlpha, map[string]any{"image": demoImage, "replicas": 2, "port": 80, "tier": "staging"}, true, ""},
		{"tier=canary main alpha schema denied", baseGroup, mainAlpha, map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "canary"}, false, "canary"},
		{"tier=canary pr-a beta schema denied", prAGroup, prABeta, map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "canary"}, false, "canary"},
		{"tier=canary port=8080 pr-b beta allowed", prBGroup, prBBeta, map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "canary"}, true, ""},
		{"tier=canary port=7999 pr-b beta webhook denied", prBGroup, prBBeta, map[string]any{"image": demoImage, "replicas": 1, "port": 7999, "tier": "canary"}, false, "PR-B"},
		{"image:latest main alpha allowed", baseGroup, mainAlpha, map[string]any{"image": "example.local/demo-app:latest", "replicas": 1, "port": 8080, "tier": "staging"}, true, ""},
		{"image:latest pr-a alpha allowed", prAGroup, prAAlpha, map[string]any{"image": "example.local/demo-app:latest", "replicas": 1, "port": 8080, "tier": "staging"}, true, ""},
		{"image:latest pr-b alpha webhook denied", prBGroup, prBAlpha, map[string]any{"image": "example.local/demo-app:latest", "replicas": 1, "port": 8080, "tier": "staging"}, false, "PR-B"},
		{"port=22 main beta webhook denied", baseGroup, mainBeta, map[string]any{"image": demoImage, "replicas": 1, "port": 22, "tier": "staging"}, false, "[handler=main group=" + baseGroup + "]"},
		{"port=22 pr-a beta webhook denied", prAGroup, prABeta, map[string]any{"image": demoImage, "replicas": 1, "port": 22, "tier": "staging"}, false, "[handler=pr-a group=" + prAGroup + "]"},
		{"port=22 pr-b beta webhook denied", prBGroup, prBBeta, map[string]any{"image": demoImage, "replicas": 1, "port": 22, "tier": "staging"}, false, "[handler=pr-b group=" + prBGroup + "]"},
	}
	for i, tc := range matrix {
		err := dryRunCreateCR(ctx, clients, tc.group, tc.ns, fmt.Sprintf("matrix-%d", i), tc.spec)
		if tc.wantAllow && err != nil {
			t.Errorf("%s: expected allow, got error: %v", tc.desc, err)
		}
		if !tc.wantAllow {
			if err == nil {
				t.Errorf("%s: expected deny containing %q, got allow", tc.desc, tc.wantSubstr)
			} else if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("%s: expected error containing %q, got: %v", tc.desc, tc.wantSubstr, err)
			}
		}
	}

	// =========================================================================
	// PROOF #3: Shared staging NetworkPolicy & VAP apply inside runtime namespaces
	// =========================================================================
	t.Log("=== PROOF #3: Shared staging policy & controller apply inside controller-created runtime namespaces ===")
	for _, rt := range []struct {
		ns   string
		name string
	}{
		{"payments-rt", "pay"},
		{"as-pr-a-payments-rt", "pay"},
		{"as-pr-a-rt-team-beta-billing", "billing"},
		{"as-pr-b-payments-rt", "pay"},
	} {
		waitForStagingNetpolAndAnnotation(t, ctx, clients, rt.ns, rt.name, 60*time.Second)
	}

	// Create CR whose Deployment inside its controller-created runtime NS uses :forbidden tag.
	createCR(t, ctx, clients, prAGroup, prAAlpha, "forbidden-app", map[string]any{
		"image": "example.local/demo-app:forbidden", "replicas": 1, "port": 8080, "tier": "staging",
	}, nil)
	blockedMsg := waitCRStatus(t, ctx, clients, prAGroup, prAAlpha, "forbidden-app", "PolicyBlocked", "pr-a", prAGroup, "as-pr-a-rt-team-alpha-forbidden-app", 60*time.Second)
	if !strings.Contains(blockedMsg, ":forbidden") {
		t.Fatalf("expected PolicyBlocked message mentioning :forbidden, got: %s", blockedMsg)
	}

	// Verify status explicitly surfaces ApplySet, managedRuntimeNamespaces, and verificationScope.
	statusRaw := runCmdOutput(t, repoRoot, cliBin, "status", "--id", "pr-a", "--json", "--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, needle := range []string{"applySetID", "managedRuntimeNamespaces", "as-pr-a-payments-rt", "verifiedAgainstStaging", "outOfScope", baseGroup} {
		if !strings.Contains(statusRaw, needle) {
			t.Fatalf("status output missing %q:\n%s", needle, statusRaw)
		}
	}

	// =========================================================================
	// PROOF #4: Stuck cleanup holds CR + runtime NS; clean teardown removes all
	// =========================================================================
	t.Log("=== PROOF #4: Ordered two-phase teardown, stall diagnostics, and zero cross-env impact ===")
	createCR(t, ctx, clients, prAGroup, prABeta, "stuck-app",
		map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "externalRef": "hold-me"},
		map[string]string{"appworkload.preview/hold-finalizer": "true"},
	)
	waitCRStatus(t, ctx, clients, prAGroup, prABeta, "stuck-app", "Ready", "pr-a", prAGroup, "as-pr-a-rt-team-beta-stuck-app", 60*time.Second)
	if _, err := clients.Kube.CoreV1().ConfigMaps(prABeta).Get(ctx, "ext-stuck-app", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected ext-stuck-app ConfigMap to exist: %v", err)
	}

	// Attempt delete with short timeout -> MUST stall on both CR and runtime NS and preserve ApplySet members.
	cmd := exec.CommandContext(ctx, cliBin, "delete", "--id", "pr-a", "--timeout", "10s", "--json",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if delErr := cmd.Run(); delErr == nil {
		t.Fatalf("expected stalled delete to exit non-zero, stdout=%s", outBuf.String())
	}
	var stalledRec state.PreviewRecord
	if err := json.Unmarshal(outBuf.Bytes(), &stalledRec); err != nil {
		t.Fatalf("failed to parse stalled delete JSON %q: %v (stderr=%s)", outBuf.String(), err, errBuf.String())
	}
	if stalledRec.Phase != state.PhaseDeleteStalled || stalledRec.StallDiagnostics == nil ||
		stalledRec.StallDiagnostics.StalledPhase != state.PhaseWaitingCRDeletion {
		t.Fatalf("unexpected stalled record: %+v", stalledRec)
	}
	foundStuckCR := false
	for _, r := range stalledRec.StallDiagnostics.RemainingCRs {
		if r.Namespace == prABeta && r.Name == "stuck-app" && len(r.Finalizers) > 0 {
			foundStuckCR = true
		}
	}
	if !foundStuckCR {
		t.Fatalf("stall diagnostics missing %s/stuck-app with finalizers: %+v", prABeta, stalledRec.StallDiagnostics.RemainingCRs)
	}
	if !slices.Contains(stalledRec.StallDiagnostics.RemainingManagedNamespaces, "as-pr-a-rt-team-beta-stuck-app") {
		t.Fatalf("stall diagnostics missing remaining runtime namespace: %+v", stalledRec.StallDiagnostics.RemainingManagedNamespaces)
	}
	// All ApplySet members must stay intact.
	for _, check := range []struct {
		label string
		fn    func() error
	}{
		{"PR-A Deployment", func() error { _, e := clients.Kube.AppsV1().Deployments(prASys).Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{}); return e }},
		{"PR-A Webhook", func() error { _, e := clients.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, config.PreviewWebhookConfigName("pr-a"), metav1.GetOptions{}); return e }},
		{"PR-A ClusterRole", func() error { _, e := clients.Kube.RbacV1().ClusterRoles().Get(ctx, config.PreviewClusterRoleName("pr-a"), metav1.GetOptions{}); return e }},
		{"PR-A CRD", func() error { _, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, config.PreviewCRDName(pluralName, prAGroup), metav1.GetOptions{}); return e }},
		{"PR-A TenantNS", func() error { _, e := clients.Kube.CoreV1().Namespaces().Get(ctx, prABeta, metav1.GetOptions{}); return e }},
	} {
		if err := check.fn(); err != nil {
			t.Fatalf("%s was prematurely deleted on stall: %v", check.label, err)
		}
	}

	// Unblock finalizer and complete teardown.
	patch := []byte(`{"metadata":{"annotations":{"appworkload.preview/hold-finalizer":null}}}`)
	gvrA := schema.GroupVersionResource{Group: prAGroup, Version: apiVersion, Resource: pluralName}
	if _, err := clients.Dynamic.Resource(gvrA).Namespace(prABeta).Patch(ctx, "stuck-app", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatalf("remove hold-finalizer annotation: %v", err)
	}
	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-a", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)

	// Assert ALL PR-A runtime NSs, tenant NSs, system NS, CRD, webhook, ClusterRole, and ApplySet parent are gone.
	for _, ns := range []string{
		"as-pr-a-payments-rt",
		"as-pr-a-rt-team-beta-billing",
		"as-pr-a-rt-team-alpha-forbidden-app",
		"as-pr-a-rt-team-beta-stuck-app",
		prAAlpha,
		prABeta,
		prASys,
	} {
		assertNotFound("PR-A namespace "+ns, func() error {
			_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			return e
		}, t)
	}
	assertNotFound("PR-A CRD", func() error {
		_, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, config.PreviewCRDName(pluralName, prAGroup), metav1.GetOptions{})
		return e
	}, t)
	assertNotFound("PR-A webhook", func() error {
		_, e := clients.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, config.PreviewWebhookConfigName("pr-a"), metav1.GetOptions{})
		return e
	}, t)
	assertNotFound("PR-A ClusterRole", func() error {
		_, e := clients.Kube.RbacV1().ClusterRoles().Get(ctx, config.PreviewClusterRoleName("pr-a"), metav1.GetOptions{})
		return e
	}, t)
	assertNotFound("PR-A ApplySet parent", func() error {
		_, e := state.Load(ctx, clients.Kube, "pr-a")
		return e
	}, t)

	// Verify main and PR-B are untouched and continue serving new CRs in team-beta!
	assertMainCRDUnchanged(t, ctx, clients, mainCRDName, origRV, origSpecJSON)
	waitCRStatus(t, ctx, clients, baseGroup, mainAlpha, "pay", "Ready", "main", baseGroup, "payments-rt", 30*time.Second)
	waitCRStatus(t, ctx, clients, prBGroup, prBAlpha, "pay", "Ready", "pr-b", prBGroup, "as-pr-b-payments-rt", 30*time.Second)

	createCR(t, ctx, clients, baseGroup, mainBeta, "main-after", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging"}, nil)
	createCR(t, ctx, clients, prBGroup, prBBeta, "prb-after", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "canary"}, nil)
	waitCRStatus(t, ctx, clients, baseGroup, mainBeta, "main-after", "Ready", "main", baseGroup, "rt-team-beta-main-after", 60*time.Second)
	waitCRStatus(t, ctx, clients, prBGroup, prBBeta, "prb-after", "Ready", "pr-b", prBGroup, "as-pr-b-rt-team-beta-prb-after", 60*time.Second)

	// Clean teardown of PR-B.
	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-b", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, ns := range []string{"as-pr-b-payments-rt", "as-pr-b-rt-team-beta-prb-after", prBAlpha, prBBeta, prBSys} {
		assertNotFound("PR-B namespace "+ns, func() error {
			_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			return e
		}, t)
	}
}

func verifyControllerFencingVAPs(t *testing.T, ctx context.Context, clients *kube.Clients, prAUser string) {
	t.Helper()
	impCfg := rest.CopyConfig(clients.Config)
	impCfg.Impersonate = rest.ImpersonationConfig{UserName: prAUser}
	impClient, err := kubernetes.NewForConfig(impCfg)
	if err != nil {
		t.Fatalf("impersonation client: %v", err)
	}

	// Allowed: DryRun create of its own prefixed runtime namespace with required labels.
	probeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "as-pr-a-rt-probe",
			Labels: map[string]string{
				config.LabelPreviewID:         "pr-a",
				config.LabelCreatedBy:         config.CreatedByPreviewController,
				config.LabelWorkloadNamespace: "true",
			},
		},
	}
	if _, err := impClient.CoreV1().Namespaces().Create(ctx, probeNS, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
		t.Fatalf("expected PR-A controller to be allowed to create prefixed runtime namespace, got: %v", err)
	}

	// Denied by apislice-namespace-fencing: creating non-prefixed or PR-B namespaces (without preview label so fencing itself fires).
	for _, badName := range []string{"rogue-ns", "as-pr-b-rt-spoof"} {
		badNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: badName}}
		_, err := impClient.CoreV1().Namespaces().Create(ctx, badNS, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		if err == nil || !strings.Contains(err.Error(), "apislice-namespace-fencing") {
			t.Fatalf("expected apislice-namespace-fencing to deny creating %s, got: %v", badName, err)
		}
	}
	// Denied by apislice-routing-label-guard or fencing when spoofing preview-id label on another prefix.
	spoofNS := probeNS.DeepCopy()
	spoofNS.Name = "as-pr-b-rt-spoof"
	if _, err := impClient.CoreV1().Namespaces().Create(ctx, spoofNS, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil ||
		(!strings.Contains(err.Error(), "apislice-namespace-fencing") && !strings.Contains(err.Error(), "apislice-routing-label-guard")) {
		t.Fatalf("expected VAP denial when spoofing preview-id on as-pr-b-rt-spoof, got: %v", err)
	}

	// Denied by apislice-namespace-fencing: deleting main/PR-B/system/tenant namespaces.
	for _, protected := range []string{"app-system", mainAlpha, prBSys, prASys, prAAlpha} {
		err := impClient.CoreV1().Namespaces().Delete(ctx, protected, metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
		if err == nil {
			t.Fatalf("expected apislice-namespace-fencing to deny deleting %s", protected)
		}
	}

	// Denied by apislice-workload-fencing: creating Deployment in team-alpha or as-pr-b-team-alpha.
	runAsNonRoot := true
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "spoof-dep",
			Labels: map[string]string{"staging.example.io/managed-by": "app-operator"},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "spoof"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "spoof"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:            "c",
						Image:           demoImage,
						SecurityContext: &corev1.SecurityContext{RunAsNonRoot: &runAsNonRoot},
					}},
				},
			},
		},
	}
	for _, badNS := range []string{mainAlpha, prBAlpha} {
		_, err := impClient.AppsV1().Deployments(badNS).Create(ctx, dep, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		if err == nil || !strings.Contains(err.Error(), "apislice-workload-fencing") {
			t.Fatalf("expected apislice-workload-fencing to deny Deployment in %s, got: %v", badNS, err)
		}
	}
}

func verifyRoutingLabelVAP(t *testing.T, ctx context.Context, clients *kube.Clients) {
	t.Helper()
	const (
		saName = "vap-test-ns-editor"
		crName = "vap-test-ns-editor"
	)
	_, err := clients.Kube.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: saName, Namespace: "default"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create test SA: %v", err)
	}
	t.Cleanup(func() {
		_ = clients.Kube.CoreV1().ServiceAccounts("default").Delete(context.Background(), saName, metav1.DeleteOptions{})
	})
	_, err = clients.Kube.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: crName},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"namespaces"}, Verbs: []string{"get", "patch", "update"}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create test ClusterRole: %v", err)
	}
	t.Cleanup(func() {
		_ = clients.Kube.RbacV1().ClusterRoles().Delete(context.Background(), crName, metav1.DeleteOptions{})
	})
	_, err = clients.Kube.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: crName},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: crName},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: saName, Namespace: "default"}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create test ClusterRoleBinding: %v", err)
	}
	t.Cleanup(func() {
		_ = clients.Kube.RbacV1().ClusterRoleBindings().Delete(context.Background(), crName, metav1.DeleteOptions{})
	})

	impCfg := rest.CopyConfig(clients.Config)
	impCfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:default:" + saName}
	impClient, err := kubernetes.NewForConfig(impCfg)
	if err != nil {
		t.Fatalf("impersonation client: %v", err)
	}
	patch := []byte(`{"metadata":{"labels":{"apislice.sh05.dev/preview-id":"spoof"}}}`)
	_, err = impClient.CoreV1().Namespaces().Patch(ctx, mainAlpha, types.MergePatchType, patch, metav1.PatchOptions{})
	if err == nil || !strings.Contains(err.Error(), "apislice.sh05.dev/preview-id") {
		t.Fatalf("expected apislice-routing-label-guard VAP denial, got: %v", err)
	}
}

func assertRuntimeResourcesExist(t *testing.T, ctx context.Context, clients *kube.Clients, ns, name string) {
	t.Helper()
	if _, err := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); err != nil {
		t.Fatalf("runtime namespace %s missing: %v", ns, err)
	}
	if _, err := clients.Kube.CoreV1().ResourceQuotas(ns).Get(ctx, "workload-quota", metav1.GetOptions{}); err != nil {
		t.Fatalf("ResourceQuota %s/workload-quota missing: %v", ns, err)
	}
	if _, err := clients.Kube.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatalf("Deployment %s/%s missing: %v", ns, name, err)
	}
	if _, err := clients.Kube.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatalf("Service %s/%s missing: %v", ns, name, err)
	}
}

func buildStagingController(ctx context.Context, repoRoot, image, kindCluster string) error {
	arch, err := build.DetectDockerArch(ctx)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", "staging-policy-controller", "./cmd/staging-policy-controller")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build staging-policy-controller: %w\n%s", err, string(out))
	}
	defer os.Remove(filepath.Join(repoRoot, "staging-policy-controller"))

	dockerCmd := exec.CommandContext(ctx, "docker", "build", "-f", filepath.Join("deploy", "staging", "Dockerfile.staging-controller"), "-t", image, ".")
	dockerCmd.Dir = repoRoot
	if out, err := dockerCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker build %s: %w\n%s", image, err, string(out))
	}
	loadCmd := exec.CommandContext(ctx, "kind", "load", "docker-image", image, "--name", kindCluster)
	if out, err := loadCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("kind load %s: %w\n%s", image, err, string(out))
	}
	return nil
}

func assertMainCRDUnchanged(t *testing.T, ctx context.Context, clients *kube.Clients, name, origRV string, origSpecJSON []byte) {
	t.Helper()
	cur, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get main CRD: %v", err)
	}
	if cur.ResourceVersion != origRV {
		t.Fatalf("main CRD resourceVersion changed: %s -> %s", origRV, cur.ResourceVersion)
	}
	curSpecJSON, err := json.Marshal(cur.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(curSpecJSON, origSpecJSON) {
		t.Fatalf("main CRD spec changed!\norig=%s\ncur=%s", origSpecJSON, curSpecJSON)
	}
}

func createCR(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name string, spec map[string]any, annotations map[string]string) {
	t.Helper()
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/" + apiVersion,
			"kind":       kindName,
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
			},
			"spec": spec,
		},
	}
	if annotations != nil {
		obj.SetAnnotations(annotations)
	}
	gvr := schema.GroupVersionResource{Group: group, Version: apiVersion, Resource: pluralName}
	if _, err := clients.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create CR %s %s/%s: %v", group, ns, name, err)
	}
}

func dryRunCreateCR(ctx context.Context, clients *kube.Clients, group, ns, name string, spec map[string]any) error {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/" + apiVersion,
			"kind":       kindName,
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
			},
			"spec": spec,
		},
	}
	gvr := schema.GroupVersionResource{Group: group, Version: apiVersion, Resource: pluralName}
	_, err := clients.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{
		DryRun: []string{metav1.DryRunAll},
	})
	return err
}

func waitCRStatus(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name, wantPhase, wantHandler, wantGroup, wantRuntimeNS string, timeout time.Duration) string {
	t.Helper()
	gvr := schema.GroupVersionResource{Group: group, Version: apiVersion, Resource: pluralName}
	deadline := time.Now().Add(timeout)
	var last string
	for {
		obj, err := clients.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
			handler, _, _ := unstructured.NestedString(obj.Object, "status", "handledBy")
			apiGrp, _, _ := unstructured.NestedString(obj.Object, "status", "apiGroup")
			rtNS, _, _ := unstructured.NestedString(obj.Object, "status", "runtimeNamespace")
			msg, _, _ := unstructured.NestedString(obj.Object, "status", "message")
			last = fmt.Sprintf("phase=%q handler=%q group=%q runtimeNS=%q msg=%q", phase, handler, apiGrp, rtNS, msg)
			if phase == wantPhase && handler == wantHandler && apiGrp == wantGroup && rtNS == wantRuntimeNS {
				return msg
			}
		} else {
			last = err.Error()
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for CR %s/%s (%s): want phase=%q handler=%q group=%q runtimeNS=%q; last=%s",
				ns, name, group, wantPhase, wantHandler, wantGroup, wantRuntimeNS, last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func waitForStagingNetpolAndAnnotation(t *testing.T, ctx context.Context, clients *kube.Clients, ns, svcName string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	npName := "staging-netpol-" + svcName
	var last string
	for {
		np, npErr := clients.Kube.NetworkingV1().NetworkPolicies(ns).Get(ctx, npName, metav1.GetOptions{})
		svc, svcErr := clients.Kube.CoreV1().Services(ns).Get(ctx, svcName, metav1.GetOptions{})
		if npErr == nil && svcErr == nil {
			if np.Labels["staging.example.io/managed-by"] == "staging-policy-controller" &&
				svc.Annotations["staging.example.io/netpol-reconciled"] == "true" &&
				svc.Annotations["staging.example.io/reconciled-by"] == "staging-policy-controller" {
				return
			}
			last = fmt.Sprintf("npLabels=%v svcAnn=%v", np.Labels, svc.Annotations)
		} else {
			last = fmt.Sprintf("npErr=%v svcErr=%v", npErr, svcErr)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for staging NetworkPolicy %s/%s: %s", ns, npName, last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func assertNotFound(label string, fn func() error, t *testing.T) {
	t.Helper()
	err := fn()
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected %s to be NotFound, got: %v", label, err)
	}
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	cmd := exec.Command("cp", "-R", src, dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cp -R %s %s failed: %v\n%s", src, dst, err, string(out))
	}
}

func runCmd(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	_ = runCmdOutput(t, dir, name, args...)
}

func runCmdOutput(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("command %s %v failed in %s: %v\nstdout:\n%s\nstderr:\n%s",
			name, args, dir, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}
