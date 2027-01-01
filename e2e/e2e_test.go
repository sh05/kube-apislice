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
	"strconv"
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
	"sigs.k8s.io/yaml"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/build"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/state"
)

const (
	baseGroup    = "workloads.example.io"
	apiVersion   = "v1alpha1"
	kindName     = "AppWorkload"
	pluralName   = "appworkloads"
	routeKind    = "AppRoute"
	routePlural  = "approutes"
	mainAlpha    = "team-alpha"
	mainBeta     = "team-beta"
	prAGroup     = "pr-a.workloads.example.io"
	prBGroup     = "pr-b.workloads.example.io"
	prASys       = "as-pr-a-system"
	prAAlpha     = "as-pr-a-team-alpha"
	prABeta      = "as-pr-a-team-beta"
	prAGamma     = "as-pr-a-team-gamma"
	prBSys       = "as-pr-b-system"
	prBAlpha     = "as-pr-b-team-alpha"
	prBBeta      = "as-pr-b-team-beta"
	prShardSys   = "as-pr-shard-system"
	prShardAlpha = "as-pr-shard-team-alpha"
	prShardBeta  = "as-pr-shard-team-beta"
	prConvGroup  = "pr-conv.workloads.example.io"
	prConvSys    = "as-pr-conv-system"
	prConvAlpha  = "as-pr-conv-team-alpha"
	prConvBeta   = "as-pr-conv-team-beta"
	demoImage    = "example.local/demo-app:v1"
	stagingImg   = "example.local/staging-policy-controller:v1"
	mainOpImage  = "example.local/app-operator:main"
	prAOpImage   = "example.local/app-operator:pr-a"
	prBOpImage   = "example.local/app-operator:pr-b"
	prShardImg   = "example.local/app-operator:pr-shard"
	prConvImg    = "example.local/app-operator:pr-conv"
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
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext, "apply", "-k", "deploy/staging")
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
	mainCRDRecords := state.NewCRDRecords(target, baseGroup)
	mainRec := &state.PreviewRecord{
		PreviewID:        "main",
		Mode:             config.ModeGroup,
		BaseGroup:        baseGroup,
		TargetGroup:      baseGroup,
		Version:          apiVersion,
		Kind:             kindName,
		Plural:           pluralName,
		CRDs:             mainCRDRecords,
		SystemNamespace:  "app-system",
		TenantNamespaces: []string{mainAlpha, mainBeta},
		OwnedResources: state.OwnedResources{
			CRD:        config.PreviewCRDName(pluralName, baseGroup),
			CRDs:       []string{config.PreviewCRDName(pluralName, baseGroup), config.PreviewCRDName(routePlural, baseGroup)},
			Deployment: config.OperatorDeploymentName,
			Service:    config.WebhookServiceName,
		},
	}
	if err := kube.Wait(ctx, clients, mainRec, 120*time.Second); err != nil {
		t.Fatalf("wait main ready: %v", err)
	}

	// Snapshot BOTH main CRDs resourceVersion + spec.
	mainWorkloadCRD := config.PreviewCRDName(pluralName, baseGroup)
	mainRouteCRD := config.PreviewCRDName(routePlural, baseGroup)
	origWorkloadRV, origWorkloadSpec := snapshotCRD(t, ctx, clients, mainWorkloadCRD)
	origRouteRV, origRouteSpec := snapshotCRD(t, ctx, clients, mainRouteCRD)

	// =========================================================================
	// PROOF #1: Multi-CRD + Kustomize overlay, auto mode, ApplySet prune, RBAC & VAP fencing
	// =========================================================================
	t.Log("=== PROOF #1: Multi-CRD + Kustomize overlay, auto mode, ApplySet prune, RBAC & VAP fencing ===")
	tmp := t.TempDir()
	prASrc := filepath.Join(tmp, "pr-a")
	prBSrc := filepath.Join(tmp, "pr-b")
	prShardSrc := filepath.Join(tmp, "pr-shard")
	copyDir(t, srcOperator, prASrc)
	copyDir(t, srcOperator, prBSrc)
	copyDir(t, srcOperator, prShardSrc)
	runCmd(t, prASrc, "git", "apply", filepath.Join(repoRoot, "e2e", "fixtures", "pr-a.patch"))
	runCmd(t, prBSrc, "git", "apply", filepath.Join(repoRoot, "e2e", "fixtures", "pr-b.patch"))
	runCmd(t, prShardSrc, "git", "apply", filepath.Join(repoRoot, "e2e", "fixtures", "pr-shard.patch"))

	// Initial apply of PR-A using --mode=auto --base-source -> must select group mode.
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-a", "--mode", "auto", "--base-source", srcOperator,
		"--source", prASrc, "--image", prAOpImage,
		"--tenant-namespaces", "team-alpha,team-beta,team-gamma",
		"--kind-cluster", kindCluster, "--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait",
		"--id", "pr-a", "--timeout", "180s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	if recA, err := state.Load(ctx, clients.Kube, "pr-a"); err != nil || recA.EffectiveMode() != config.ModeGroup {
		t.Fatalf("expected pr-a to auto-select group mode, got rec=%+v err=%v", recA, err)
	}
	if _, err := clients.Kube.CoreV1().Namespaces().Get(ctx, prAGamma, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected %s to exist before ApplySet prune: %v", prAGamma, err)
	}
	// Verify Kustomize overlay patch reached the cluster Deployment.
	depA, err := clients.Kube.AppsV1().Deployments(prASys).Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pr-a Deployment: %v", err)
	}
	if got := depA.Spec.Template.Annotations["apislice.example.io/kustomize-overlay"]; got != "config/apislice" {
		t.Fatalf("expected kustomize overlay annotation config/apislice, got %q", got)
	}

	// Re-apply PR-A with gamma removed -> KEP-3659 ApplySet pruning removes as-pr-a-team-gamma!
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-a", "--mode", "group", "--source", prASrc, "--image", prAOpImage,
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
		"--id", "pr-b", "--mode", "auto", "--base-source", srcOperator,
		"--source", prBSrc, "--image", prBOpImage,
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

	// Verify VAP fencing via real impersonation of PR-A controller SA + non-platform editor SA + platform GC SA.
	verifyControllerFencingVAPs(t, ctx, clients, prAUser)
	verifyRoutingLabelVAP(t, ctx, clients)
	verifyPlatformGCGuardVAP(t, ctx, clients, mainWorkloadCRD, mainBundle.ValidatingWebhook.Name)

	// =========================================================================
	// PROOF #2: Concurrent multi-CRD CRs, runtime namespaces & validation matrix
	// =========================================================================
	t.Log("=== PROOF #2: Multi-CRD CRs, controller-created runtime namespaces & validation matrix ===")
	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)
	assertCRDUnchanged(t, ctx, clients, mainRouteCRD, origRouteRV, origRouteSpec)

	createCR(t, ctx, clients, baseGroup, mainAlpha, "pay", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "runtimeNamespace": "payments-rt"}, nil, nil)
	createCR(t, ctx, clients, prAGroup, prAAlpha, "pay", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "runtimeNamespace": "payments-rt"}, nil, nil)
	createCR(t, ctx, clients, prBGroup, prBAlpha, "pay", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "runtimeNamespace": "payments-rt"}, nil, nil)
	createCR(t, ctx, clients, prAGroup, prABeta, "billing", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging"}, nil, nil)

	waitCRStatus(t, ctx, clients, baseGroup, mainAlpha, "pay", "Ready", "main", baseGroup, "payments-rt", 60*time.Second)
	waitCRStatus(t, ctx, clients, prAGroup, prAAlpha, "pay", "Ready", "pr-a", prAGroup, "as-pr-a-payments-rt", 60*time.Second)
	waitCRStatus(t, ctx, clients, prBGroup, prBAlpha, "pay", "Ready", "pr-b", prBGroup, "as-pr-b-payments-rt", 60*time.Second)
	waitCRStatus(t, ctx, clients, prAGroup, prABeta, "billing", "Ready", "pr-a", prAGroup, "as-pr-a-rt-team-beta-billing", 60*time.Second)

	// Multi-CRD check: create AppRoute resources on main and PR-A and assert ConfigMap/route-* materialization.
	createRouteCR(t, ctx, clients, baseGroup, mainAlpha, "pay-route", map[string]any{"workloadName": "pay", "host": "pay.example.io", "pathPrefix": "/", "weight": 80}, nil)
	createRouteCR(t, ctx, clients, prAGroup, prAAlpha, "pay-route", map[string]any{"workloadName": "pay", "host": "pay.pr-a.example.io", "pathPrefix": "/api", "weight": 40}, nil)
	waitRouteStatus(t, ctx, clients, baseGroup, mainAlpha, "pay-route", "main", baseGroup, "group", 60*time.Second)
	waitRouteStatus(t, ctx, clients, prAGroup, prAAlpha, "pay-route", "pr-a", prAGroup, "group", 60*time.Second)
	if _, err := clients.Kube.CoreV1().ConfigMaps(mainAlpha).Get(ctx, "route-pay-route", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected route ConfigMap for main AppRoute: %v", err)
	}
	if _, err := clients.Kube.CoreV1().ConfigMaps(prAAlpha).Get(ctx, "route-pay-route", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected route ConfigMap for PR-A AppRoute: %v", err)
	}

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

	// AppWorkload validation matrix spanning BOTH team-alpha and team-beta tenant namespaces.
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
		err := dryRunCreateCR(ctx, clients, tc.group, tc.ns, fmt.Sprintf("matrix-%d", i), tc.spec, nil)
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

	// AppRoute webhook matrix (multi-webhook isolation).
	routeMatrix := []struct {
		desc       string
		group      string
		ns         string
		spec       map[string]any
		wantAllow  bool
		wantSubstr string
	}{
		{"route weight=80 main allowed", baseGroup, mainAlpha, map[string]any{"workloadName": "pay", "host": "ok.example.io", "pathPrefix": "/", "weight": 80}, true, ""},
		{"route weight=80 pr-a denied", prAGroup, prAAlpha, map[string]any{"workloadName": "pay", "host": "ok.example.io", "pathPrefix": "/", "weight": 80}, false, "PR-A"},
		{"route weight=80 pr-b allowed", prBGroup, prBAlpha, map[string]any{"workloadName": "pay", "host": "ok.example.io", "pathPrefix": "/", "weight": 80}, true, ""},
		{"route .internal host main denied", baseGroup, mainAlpha, map[string]any{"workloadName": "pay", "host": "secret.internal", "pathPrefix": "/", "weight": 10}, false, "[handler=main group=" + baseGroup + "]"},
		{"route .internal host pr-a denied", prAGroup, prABeta, map[string]any{"workloadName": "pay", "host": "secret.internal", "pathPrefix": "/", "weight": 10}, false, "[handler=pr-a group=" + prAGroup + "]"},
	}
	for i, tc := range routeMatrix {
		err := dryRunCreateRouteCR(ctx, clients, tc.group, tc.ns, fmt.Sprintf("rmatrix-%d", i), tc.spec, nil)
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

	createCR(t, ctx, clients, prAGroup, prAAlpha, "forbidden-app", map[string]any{
		"image": "example.local/demo-app:forbidden", "replicas": 1, "port": 8080, "tier": "staging",
	}, nil, nil)
	blockedMsg := waitCRStatus(t, ctx, clients, prAGroup, prAAlpha, "forbidden-app", "PolicyBlocked", "pr-a", prAGroup, "as-pr-a-rt-team-alpha-forbidden-app", 60*time.Second)
	if !strings.Contains(blockedMsg, ":forbidden") {
		t.Fatalf("expected PolicyBlocked message mentioning :forbidden, got: %s", blockedMsg)
	}

	statusRaw := runCmdOutput(t, repoRoot, cliBin, "status", "--id", "pr-a", "--json", "--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, needle := range []string{"applySetID", "managedRuntimeNamespaces", "as-pr-a-payments-rt", "verifiedAgainstStaging", "outOfScope", "liveCRCountsByCRD", baseGroup} {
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
		nil,
	)
	waitCRStatus(t, ctx, clients, prAGroup, prABeta, "stuck-app", "Ready", "pr-a", prAGroup, "as-pr-a-rt-team-beta-stuck-app", 60*time.Second)
	if _, err := clients.Kube.CoreV1().ConfigMaps(prABeta).Get(ctx, "ext-stuck-app", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected ext-stuck-app ConfigMap to exist: %v", err)
	}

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
	for _, check := range []struct {
		label string
		fn    func() error
	}{
		{"PR-A Deployment", func() error { _, e := clients.Kube.AppsV1().Deployments(prASys).Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{}); return e }},
		{"PR-A Webhook", func() error { _, e := clients.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, config.PreviewWebhookConfigName("pr-a"), metav1.GetOptions{}); return e }},
		{"PR-A ClusterRole", func() error { _, e := clients.Kube.RbacV1().ClusterRoles().Get(ctx, config.PreviewClusterRoleName("pr-a"), metav1.GetOptions{}); return e }},
		{"PR-A AppWorkload CRD", func() error { _, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, config.PreviewCRDName(pluralName, prAGroup), metav1.GetOptions{}); return e }},
		{"PR-A AppRoute CRD", func() error { _, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, config.PreviewCRDName(routePlural, prAGroup), metav1.GetOptions{}); return e }},
		{"PR-A TenantNS", func() error { _, e := clients.Kube.CoreV1().Namespaces().Get(ctx, prABeta, metav1.GetOptions{}); return e }},
	} {
		if err := check.fn(); err != nil {
			t.Fatalf("%s was prematurely deleted on stall: %v", check.label, err)
		}
	}

	patch := []byte(`{"metadata":{"annotations":{"appworkload.preview/hold-finalizer":null}}}`)
	gvrA := schema.GroupVersionResource{Group: prAGroup, Version: apiVersion, Resource: pluralName}
	if _, err := clients.Dynamic.Resource(gvrA).Namespace(prABeta).Patch(ctx, "stuck-app", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatalf("remove hold-finalizer annotation: %v", err)
	}
	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-a", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)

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
	for _, crdName := range []string{config.PreviewCRDName(pluralName, prAGroup), config.PreviewCRDName(routePlural, prAGroup)} {
		assertNotFound("PR-A CRD "+crdName, func() error {
			_, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crdName, metav1.GetOptions{})
			return e
		}, t)
	}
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

	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)
	assertCRDUnchanged(t, ctx, clients, mainRouteCRD, origRouteRV, origRouteSpec)

	// =========================================================================
	// PROOF #5: Auto-selected label sharding mode (shared CRD, zero rewrite)
	// =========================================================================
	t.Log("=== PROOF #5: Auto-selected label sharding mode (shared CRD, main isolation, clean teardown) ===")
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-shard", "--mode", "auto", "--base-source", srcOperator,
		"--source", prShardSrc, "--image", prShardImg,
		"--tenant-namespaces", "team-alpha,team-beta",
		"--kind-cluster", kindCluster, "--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait",
		"--id", "pr-shard", "--timeout", "180s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)

	recShard, err := state.Load(ctx, clients.Kube, "pr-shard")
	if err != nil {
		t.Fatalf("load pr-shard record: %v", err)
	}
	if recShard.EffectiveMode() != config.ModeShard || recShard.TargetGroup != baseGroup {
		t.Fatalf("expected pr-shard to auto-select shard mode with baseGroup, got mode=%s group=%s reason=%q",
			recShard.EffectiveMode(), recShard.TargetGroup, recShard.ModeReason)
	}
	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)
	assertCRDUnchanged(t, ctx, clients, mainRouteCRD, origRouteRV, origRouteSpec)
	assertNotFound("pr-shard must not create an isolated CRD", func() error {
		_, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, config.PreviewCRDName(pluralName, "pr-shard."+baseGroup), metav1.GetOptions{})
		return e
	}, t)

	// Verify main ignores preview-id labeled CR placed in team-alpha.
	shardLabel := map[string]string{config.LabelPreviewID: "pr-shard"}
	createCR(t, ctx, clients, baseGroup, mainAlpha, "ignored-by-main",
		map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging"}, nil, shardLabel)
	time.Sleep(4 * time.Second)
	gvrMain := schema.GroupVersionResource{Group: baseGroup, Version: apiVersion, Resource: pluralName}
	ignoredObj, err := clients.Dynamic.Resource(gvrMain).Namespace(mainAlpha).Get(ctx, "ignored-by-main", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get ignored-by-main CR: %v", err)
	}
	if handledBy, _, _ := unstructured.NestedString(ignoredObj.Object, "status", "handledBy"); handledBy != "" {
		t.Fatalf("main controller unexpectedly reconciled preview-labeled CR: handledBy=%q", handledBy)
	}
	if err := clients.Dynamic.Resource(gvrMain).Namespace(mainAlpha).Delete(ctx, "ignored-by-main", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete ignored-by-main CR: %v", err)
	}
	waitNotFound(t, "ignored-by-main CR", 15*time.Second, func() error {
		_, e := clients.Dynamic.Resource(gvrMain).Namespace(mainAlpha).Get(ctx, "ignored-by-main", metav1.GetOptions{})
		return e
	})

	// Verify shard webhook rule (port 9999 denied on pr-shard, allowed on main).
	if err := dryRunCreateCR(ctx, clients, baseGroup, mainAlpha, "main-port-9999",
		map[string]any{"image": demoImage, "replicas": 1, "port": 9999, "tier": "staging"}, nil); err != nil {
		t.Fatalf("expected main to allow port 9999, got: %v", err)
	}
	if err := dryRunCreateCR(ctx, clients, baseGroup, prShardAlpha, "shard-port-9999",
		map[string]any{"image": demoImage, "replicas": 1, "port": 9999, "tier": "staging"}, shardLabel); err == nil || !strings.Contains(err.Error(), "PR-SHARD") {
		t.Fatalf("expected PR-SHARD webhook to deny port 9999, got: %v", err)
	}

	// Verify shard reconciles AppWorkload + AppRoute with shared CRD and isolated runtime NS + NetPol.
	createCR(t, ctx, clients, baseGroup, prShardAlpha, "pay",
		map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging", "runtimeNamespace": "payments-rt"}, nil, shardLabel)
	msg := waitCRStatus(t, ctx, clients, baseGroup, prShardAlpha, "pay", "Ready", "pr-shard", baseGroup, "as-pr-shard-payments-rt", 60*time.Second)
	if msg != "reconciled-by-pr-shard" {
		t.Fatalf("expected status.message=reconciled-by-pr-shard, got %q", msg)
	}
	assertRuntimeResourcesExist(t, ctx, clients, "as-pr-shard-payments-rt", "pay")
	waitForStagingNetpolAndAnnotation(t, ctx, clients, "as-pr-shard-payments-rt", "pay", 60*time.Second)

	createRouteCR(t, ctx, clients, baseGroup, prShardBeta, "shard-route",
		map[string]any{"workloadName": "pay", "host": "shard.example.io", "pathPrefix": "/s", "weight": 100}, shardLabel)
	waitRouteStatus(t, ctx, clients, baseGroup, prShardBeta, "shard-route", "pr-shard", baseGroup, "shard", 60*time.Second)

	// Delete pr-shard -> must remove only shard CRs and namespaces while preserving shared CRDs & main CR!
	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-shard", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, ns := range []string{"as-pr-shard-payments-rt", prShardAlpha, prShardBeta, prShardSys} {
		assertNotFound("pr-shard namespace "+ns, func() error {
			_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			return e
		}, t)
	}
	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)
	assertCRDUnchanged(t, ctx, clients, mainRouteCRD, origRouteRV, origRouteSpec)
	waitCRStatus(t, ctx, clients, baseGroup, mainAlpha, "pay", "Ready", "main", baseGroup, "payments-rt", 30*time.Second)
	waitCRStatus(t, ctx, clients, prBGroup, prBAlpha, "pay", "Ready", "pr-b", prBGroup, "as-pr-b-payments-rt", 30*time.Second)

	createCR(t, ctx, clients, baseGroup, mainBeta, "main-after", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging"}, nil, nil)
	createCR(t, ctx, clients, prBGroup, prBBeta, "prb-after", map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "canary"}, nil, nil)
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

	// =========================================================================
	// PROOF #6: Multi-version CRD + Conversion Webhook & backend survival on delete stall
	// =========================================================================
	t.Log("=== PROOF #6: Multi-version CRD + Conversion Webhook & backend survival during delete ===")
	prConvSrc := filepath.Join(tmp, "pr-conv")
	copyDir(t, srcOperator, prConvSrc)
	runCmd(t, prConvSrc, "git", "apply", filepath.Join(repoRoot, "e2e", "fixtures", "pr-conv.patch"))

	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-conv", "--mode", "auto", "--base-source", srcOperator,
		"--source", prConvSrc, "--image", prConvImg,
		"--tenant-namespaces", "team-alpha,team-beta",
		"--kind-cluster", kindCluster, "--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait",
		"--id", "pr-conv", "--timeout", "180s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)

	recConv, err := state.Load(ctx, clients.Kube, "pr-conv")
	if err != nil {
		t.Fatalf("load pr-conv record: %v", err)
	}
	if recConv.EffectiveMode() != config.ModeGroup {
		t.Fatalf("expected pr-conv to auto-select group mode, got %s (%s)", recConv.EffectiveMode(), recConv.ModeReason)
	}

	// Verify CRD versions, storage version switch, and auto-wired conversion clientConfig.
	convCRDName := config.PreviewCRDName(pluralName, prConvGroup)
	convCRD, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, convCRDName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pr-conv CRD: %v", err)
	}
	storageMap := map[string]bool{}
	for _, v := range convCRD.Spec.Versions {
		storageMap[v.Name] = v.Storage
	}
	if storageMap["v1alpha1"] || !storageMap["v1beta1"] {
		t.Fatalf("expected v1alpha1 storage=false and v1beta1 storage=true on %s, got %v", convCRDName, storageMap)
	}
	if convCRD.Spec.Conversion == nil || convCRD.Spec.Conversion.Strategy != "Webhook" ||
		convCRD.Spec.Conversion.Webhook == nil || convCRD.Spec.Conversion.Webhook.ClientConfig == nil ||
		convCRD.Spec.Conversion.Webhook.ClientConfig.Service == nil ||
		convCRD.Spec.Conversion.Webhook.ClientConfig.Service.Namespace != prConvSys ||
		len(convCRD.Spec.Conversion.Webhook.ClientConfig.CABundle) == 0 {
		t.Fatalf("unexpected conversion webhook config on %s: %+v", convCRDName, convCRD.Spec.Conversion)
	}
	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)

	// 1) Create via v1alpha1 (port: 9090) -> GET via v1beta1 (servicePort: 9090, profile: standard).
	createCRVer(t, ctx, clients, prConvGroup, "v1alpha1", prConvAlpha, "conv-from-v1alpha1",
		map[string]any{"image": demoImage, "replicas": 1, "port": 9090, "tier": "staging", "runtimeNamespace": "conv-a-rt"}, nil, nil)
	waitCRStatusVer(t, ctx, clients, prConvGroup, "v1beta1", prConvAlpha, "conv-from-v1alpha1", "Ready", "pr-conv", prConvGroup, "as-pr-conv-conv-a-rt", 60*time.Second)

	gvrConvV1B1 := schema.GroupVersionResource{Group: prConvGroup, Version: "v1beta1", Resource: pluralName}
	gvrConvV1A1 := schema.GroupVersionResource{Group: prConvGroup, Version: "v1alpha1", Resource: pluralName}
	gotV1B1, err := clients.Dynamic.Resource(gvrConvV1B1).Namespace(prConvAlpha).Get(ctx, "conv-from-v1alpha1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get conv-from-v1alpha1 via v1beta1: %v", err)
	}
	sp, _, _ := unstructured.NestedInt64(gotV1B1.Object, "spec", "servicePort")
	prof, _, _ := unstructured.NestedString(gotV1B1.Object, "spec", "profile")
	if sp != 9090 || prof != "standard" {
		t.Fatalf("expected converted v1beta1 spec servicePort=9090 profile=standard, got servicePort=%d profile=%q", sp, prof)
	}
	convSvc, err := clients.Kube.CoreV1().Services("as-pr-conv-conv-a-rt").Get(ctx, "conv-from-v1alpha1", metav1.GetOptions{})
	if err != nil || len(convSvc.Spec.Ports) == 0 || convSvc.Spec.Ports[0].Port != 9090 {
		t.Fatalf("expected runtime Service port 9090, got svc=%+v err=%v", convSvc, err)
	}

	// 2) Create via v1beta1 (servicePort: 8085, profile: high-availability, replicas: 2) -> GET via v1alpha1 (port: 8085).
	createCRVer(t, ctx, clients, prConvGroup, "v1beta1", prConvBeta, "conv-from-v1beta1",
		map[string]any{"image": demoImage, "replicas": 2, "servicePort": 8085, "tier": "staging", "profile": "high-availability", "runtimeNamespace": "conv-b-rt"}, nil, nil)
	waitCRStatusVer(t, ctx, clients, prConvGroup, "v1beta1", prConvBeta, "conv-from-v1beta1", "Ready", "pr-conv", prConvGroup, "as-pr-conv-conv-b-rt", 60*time.Second)

	gotV1A1, err := clients.Dynamic.Resource(gvrConvV1A1).Namespace(prConvBeta).Get(ctx, "conv-from-v1beta1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get conv-from-v1beta1 via v1alpha1: %v", err)
	}
	portV1A1, _, _ := unstructured.NestedInt64(gotV1A1.Object, "spec", "port")
	if portV1A1 != 8085 {
		t.Fatalf("expected converted v1alpha1 spec.port=8085, got %d", portV1A1)
	}

	// Validate v1beta1 webhook rule (high-availability requires replicas >= 2).
	if err := dryRunCreateCRVer(ctx, clients, prConvGroup, "v1beta1", prConvBeta, "ha-bad",
		map[string]any{"image": demoImage, "replicas": 1, "servicePort": 8080, "tier": "staging", "profile": "high-availability"}, nil); err == nil || !strings.Contains(err.Error(), "PR-CONV") {
		t.Fatalf("expected PR-CONV webhook denial for HA with replicas=1, got: %v", err)
	}

	// 3) Prove conversion backend stays alive while delete is stalled on a CR created via v1alpha1!
	createCRVer(t, ctx, clients, prConvGroup, "v1alpha1", prConvAlpha, "conv-stuck",
		map[string]any{"image": demoImage, "replicas": 1, "port": 8888, "tier": "staging"},
		map[string]string{"appworkload.preview/hold-finalizer": "true"}, nil)
	waitCRStatusVer(t, ctx, clients, prConvGroup, "v1beta1", prConvAlpha, "conv-stuck", "Ready", "pr-conv", prConvGroup, "as-pr-conv-rt-team-alpha-conv-stuck", 60*time.Second)

	convDelCmd := exec.CommandContext(ctx, cliBin, "delete", "--id", "pr-conv", "--timeout", "10s", "--json",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	var convOut, convErr bytes.Buffer
	convDelCmd.Stdout = &convOut
	convDelCmd.Stderr = &convErr
	if err := convDelCmd.Run(); err == nil {
		t.Fatalf("expected pr-conv delete to stall on conv-stuck, stdout=%s", convOut.String())
	}
	var convStall state.PreviewRecord
	if err := json.Unmarshal(convOut.Bytes(), &convStall); err != nil {
		t.Fatalf("parse stalled pr-conv delete JSON: %v (stdout=%s stderr=%s)", err, convOut.String(), convErr.String())
	}
	if convStall.Phase != state.PhaseDeleteStalled || convStall.StallDiagnostics == nil ||
		!slices.Contains(convStall.StallDiagnostics.ConversionProtectedCRDs, convCRDName) {
		t.Fatalf("expected DeleteStalled with conversionProtectedCRDs containing %s, got %+v", convCRDName, convStall)
	}

	// Live GET via NON-STORAGE version (v1alpha1) MUST still succeed during DeleteStalled!
	stillConvertible, err := clients.Dynamic.Resource(gvrConvV1A1).Namespace(prConvAlpha).Get(ctx, "conv-stuck", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("conversion backend did not stay alive during stalled delete: %v", err)
	}
	if p, _, _ := unstructured.NestedInt64(stillConvertible.Object, "spec", "port"); p != 8888 {
		t.Fatalf("expected conv-stuck v1alpha1 spec.port=8888 while stalled, got %d", p)
	}
	if _, err := clients.Kube.AppsV1().Deployments(prConvSys).Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{}); err != nil {
		t.Fatalf("pr-conv Deployment was prematurely deleted while stalled: %v", err)
	}
	if _, err := clients.Kube.CoreV1().Secrets(prConvSys).Get(ctx, config.WebhookTLSSecretName, metav1.GetOptions{}); err != nil {
		t.Fatalf("pr-conv TLS Secret was prematurely deleted while stalled: %v", err)
	}

	// Unblock finalizer and complete teardown cleanly.
	if _, err := clients.Dynamic.Resource(gvrConvV1B1).Namespace(prConvAlpha).Patch(ctx, "conv-stuck", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatalf("unblock conv-stuck finalizer: %v", err)
	}
	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-conv", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, ns := range []string{"as-pr-conv-conv-a-rt", "as-pr-conv-conv-b-rt", "as-pr-conv-rt-team-alpha-conv-stuck", prConvAlpha, prConvBeta, prConvSys} {
		assertNotFound("pr-conv namespace "+ns, func() error {
			_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			return e
		}, t)
	}
	assertNotFound("pr-conv CRD "+convCRDName, func() error {
		_, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, convCRDName, metav1.GetOptions{})
		return e
	}, t)
	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)
	assertCRDUnchanged(t, ctx, clients, mainRouteCRD, origRouteRV, origRouteSpec)

	// =========================================================================
	// PROOF #7: Markdown PR summary, apislice gc, and CronJob in-cluster Job run
	// =========================================================================
	t.Log("=== PROOF #7: status --markdown, apislice gc, and CronJob execution ===")
	// Reuse already-loaded prShardImg with --skip-build for fast GC fixture slices.
	for _, gid := range []string{"pr-gc-old", "pr-gc-fresh", "pr-gc-held"} {
		runCmd(t, repoRoot, cliBin, "apply",
			"--id", gid, "--mode", "shard", "--source", prShardSrc, "--image", prShardImg,
			"--skip-build", "--tenant-namespaces", "team-alpha",
			"--kubeconfig", kubeconfig, "--context", kubeContext)
		runCmd(t, repoRoot, cliBin, "wait",
			"--id", gid, "--timeout", "120s",
			"--kubeconfig", kubeconfig, "--context", kubeContext)
	}

	// Verify status --markdown renders sticky marker, mode, CRDs table, and verification scope.
	mdOut := runCmdOutput(t, repoRoot, cliBin, "status", "--id", "pr-gc-fresh", "--markdown",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, needle := range []string{
		"<!-- apislice-status:pr-gc-fresh -->",
		"| Mode | `shard` |",
		"| Cert Expires At |",
		"#### CRDs",
		"#### Verification Scope",
	} {
		if !strings.Contains(mdOut, needle) {
			t.Fatalf("status --markdown missing %q:\n%s", needle, mdOut)
		}
	}

	// Verify apislice list outputs all managed slices.
	listMD := runCmdOutput(t, repoRoot, cliBin, "list", "--markdown",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, needle := range []string{"pr-gc-old", "pr-gc-fresh", "pr-gc-held"} {
		if !strings.Contains(listMD, needle) {
			t.Fatalf("list --markdown missing %q:\n%s", needle, listMD)
		}
	}

	// Backdate pr-gc-old UpdatedAt by 2 hours so it exceeds --ttl 10m.
	backdateRecord(t, ctx, clients, "pr-gc-old", time.Now().UTC().Add(-2*time.Hour))

	// Put pr-gc-held into DeleteStalled via a held CR.
	heldLabel := map[string]string{config.LabelPreviewID: "pr-gc-held"}
	createCR(t, ctx, clients, baseGroup, "as-pr-gc-held-team-alpha", "held-cr",
		map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging"},
		map[string]string{"appworkload.preview/hold-finalizer": "true"}, heldLabel)
	waitCRStatus(t, ctx, clients, baseGroup, "as-pr-gc-held-team-alpha", "held-cr", "Ready", "pr-gc-held", baseGroup, "as-pr-gc-held-rt-team-alpha-held-cr", 60*time.Second)
	heldDel := exec.CommandContext(ctx, cliBin, "delete", "--id", "pr-gc-held", "--timeout", "6s", "--kubeconfig", kubeconfig, "--context", kubeContext)
	if err := heldDel.Run(); err == nil {
		t.Fatalf("expected pr-gc-held delete to stall")
	}

	// Dry-run GC must mark pr-gc-old and pr-gc-held as would-delete, and pr-gc-fresh as skipped; also verify --metrics-file.
	metricsPath := filepath.Join(tmp, "gc-metrics.prom")
	dryJSON := runCmdOutput(t, repoRoot, cliBin, "gc", "--ttl", "10m", "--dry-run", "--json", "--metrics-file", metricsPath,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	metricsRaw, err := os.ReadFile(metricsPath)
	if err != nil || !strings.Contains(string(metricsRaw), "apislice_gc_candidates_total 2") {
		t.Fatalf("expected Prometheus metrics file with candidates=2, err=%v content=%s", err, string(metricsRaw))
	}
	var dryRep kube.GCReport
	if err := json.Unmarshal([]byte(dryJSON), &dryRep); err != nil {
		t.Fatalf("unmarshal gc dry-run JSON: %v\n%s", err, dryJSON)
	}
	dryActions := map[string]kube.GCAction{}
	for _, it := range dryRep.Items {
		dryActions[it.PreviewID] = it.Action
	}
	if dryActions["pr-gc-old"] != kube.GCActionWouldDelete || dryActions["pr-gc-held"] != kube.GCActionWouldDelete || dryActions["pr-gc-fresh"] != kube.GCActionSkipped {
		t.Fatalf("unexpected GC dry-run actions: %+v", dryActions)
	}

	// Build apislice container image and load into kind, then execute deploy/platform/gc-cronjob.yaml as a one-shot Job!
	const apisliceImg = "example.local/apislice:e2e"
	if err := buildAPISliceImage(ctx, repoRoot, apisliceImg, kindCluster); err != nil {
		t.Fatalf("build apislice GC image: %v", err)
	}
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext, "apply", "-k", "deploy/platform")
	patchCJ := fmt.Sprintf(`{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"apislice-gc","image":%q,"args":["gc","--ttl=10m","--stalled-ttl=0s","--timeout=20s","--json"]}]}}}}}}`, apisliceImg)
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"-n", config.PlatformNamespace, "patch", "cronjob", "apislice-gc", "--type=strategic", "-p", patchCJ)
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"-n", config.PlatformNamespace, "create", "job", "gc-e2e-run", "--from=cronjob/apislice-gc")
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"-n", config.PlatformNamespace, "wait", "--for=condition=complete", "job/gc-e2e-run", "--timeout=180s")

	// pr-gc-old must be reclaimed by the in-cluster CronJob Job; pr-gc-fresh and main must stay intact.
	assertNotFound("GC reclaimed pr-gc-old record", func() error {
		_, e := state.Load(ctx, clients.Kube, "pr-gc-old")
		return e
	}, t)
	assertNotFound("GC reclaimed pr-gc-old system NS", func() error {
		_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, "as-pr-gc-old-system", metav1.GetOptions{})
		return e
	}, t)
	if _, err := state.Load(ctx, clients.Kube, "pr-gc-fresh"); err != nil {
		t.Fatalf("pr-gc-fresh should stay alive after GC: %v", err)
	}
	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)
	assertCRDUnchanged(t, ctx, clients, mainRouteCRD, origRouteRV, origRouteSpec)

	// Unblock pr-gc-held and confirm a subsequent GC pass reclaims it cleanly.
	if _, err := clients.Dynamic.Resource(gvrMain).Namespace("as-pr-gc-held-team-alpha").Patch(ctx, "held-cr", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatalf("unblock held-cr: %v", err)
	}
	runCmd(t, repoRoot, cliBin, "gc", "--ttl", "10m", "--timeout", "120s", "--markdown",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	assertNotFound("GC reclaimed pr-gc-held record", func() error {
		_, e := state.Load(ctx, clients.Kube, "pr-gc-held")
		return e
	}, t)

	// Clean teardown of pr-gc-fresh.
	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-gc-fresh", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	assertNotFound("pr-gc-fresh system NS", func() error {
		_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, "as-pr-gc-fresh-system", metav1.GetOptions{})
		return e
	}, t)

	// =========================================================================
	// PROOF #8: PreviewSlice CRD & apislice-operator via Helm Chart (zero-trust CI submitter, guardrail reject, live /metrics, DeleteStalled auto-requeue)
	// =========================================================================
	t.Log("=== PROOF #8: PreviewSlice CRD & apislice-operator (Helm Chart + live /metrics) ===")
	const operatorImg = "example.local/apislice-operator:e2e"
	if err := buildAPISliceOperatorImage(ctx, repoRoot, operatorImg, kindCluster); err != nil {
		t.Fatalf("build apislice-operator image: %v", err)
	}
	runCmd(t, repoRoot, "helm", "upgrade", "--install", "kube-apislice", "charts/kube-apislice",
		"--kubeconfig", kubeconfig, "--kube-context", kubeContext,
		"--namespace", config.PlatformNamespace,
		"--set", "serviceAccount.create=false",
		"--set", "vaps.enabled=false",
		"--set", "gcCronJob.enabled=false",
		"--set", "operator.image.repository=example.local/apislice-operator",
		"--set", "operator.image.tag=e2e",
		"--set", "operator.allowedProxyImages[0]=example.local/",
		"--wait", "--timeout", "120s")
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"-n", config.PlatformNamespace, "rollout", "status", "deployment/apislice-operator", "--timeout=120s")

	// Verify apislice doctor reports healthy prerequisites against the live cluster.
	doctorJSON := runCmdOutput(t, repoRoot, cliBin, "doctor",
		"--source", srcOperator, "--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext, "--json")
	var doctorRep struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal([]byte(doctorJSON), &doctorRep); err != nil || !doctorRep.OK {
		t.Fatalf("expected apislice doctor ok=true, err=%v out=%s", err, doctorJSON)
	}

	opRenderDir := filepath.Join(tmp, "op-render")
	runCmd(t, repoRoot, cliBin, "render",
		"--id", "pr-op", "--mode", "shard", "--source", prShardSrc, "--image", prShardImg,
		"--tenant-namespaces", "team-alpha", "--enforce-psa-restricted", "--network-policy", "--emit-cr", "--out", opRenderDir)

	ciSA := "system:serviceaccount:" + config.PlatformNamespace + ":apislice-ci-submitter"
	// Verify low-privilege CI submitter is denied direct Namespace and CRD creation.
	for _, args := range [][]string{
		{"--kubeconfig", kubeconfig, "--context", kubeContext, "--as=" + ciSA, "create", "namespace", "ci-direct-denied", "--dry-run=server"},
		{"--kubeconfig", kubeconfig, "--context", kubeContext, "--as=" + ciSA, "apply", "--dry-run=server", "-f", "deploy/operator/crd/platform.apislice.sh05.dev_previewslices.yaml"},
	} {
		denyCmd := exec.CommandContext(ctx, "kubectl", args...)
		denyCmd.Dir = repoRoot
		out, err := denyCmd.CombinedOutput()
		if err == nil || !strings.Contains(strings.ToLower(string(out)), "forbidden") {
			t.Fatalf("expected Forbidden for ci-submitter %v, err=%v out=%s", args, err, string(out))
		}
	}

	// Submit valid pr-op via impersonated low-privilege CI submitter SA using Server-Side Apply (handles gzip BinaryData Bundles cleanly).
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"--as="+ciSA, "apply", "--server-side", "--force-conflicts", "-f", filepath.Join(opRenderDir, "previewslice.yaml"))

	psGVR := schema.GroupVersionResource{
		Group:    platformv1alpha1.GroupVersion.Group,
		Version:  platformv1alpha1.GroupVersion.Version,
		Resource: "previewslices",
	}
	opReadyObj := waitPreviewSlicePhase(t, ctx, clients, psGVR, "pr-op", "Ready", 180*time.Second)
	certExp, _, _ := unstructured.NestedString(opReadyObj.Object, "status", "certExpiresAt")
	opSysNS, _, _ := unstructured.NestedString(opReadyObj.Object, "status", "systemNamespace")
	if certExp == "" || opSysNS != "as-pr-op-system" {
		t.Fatalf("unexpected Ready PreviewSlice pr-op status: certExpiresAt=%q systemNamespace=%q", certExp, opSysNS)
	}

	// Verify PSA restricted labels and system NetworkPolicy synthesized by apislice-operator.
	for _, nsName := range []string{"as-pr-op-system", "as-pr-op-team-alpha"} {
		nsObj, nsErr := clients.Kube.CoreV1().Namespaces().Get(ctx, nsName, metav1.GetOptions{})
		if nsErr != nil || nsObj.Labels[config.LabelPSAEnforce] != "restricted" {
			t.Fatalf("expected %s=%q on %s, got labels=%v err=%v", config.LabelPSAEnforce, "restricted", nsName, nsObj.Labels, nsErr)
		}
	}
	npObj, npErr := clients.Kube.NetworkingV1().NetworkPolicies("as-pr-op-system").Get(ctx, config.SystemNetworkPolicyName, metav1.GetOptions{})
	if npErr != nil || npObj.Labels[config.LabelPreviewID] != "pr-op" {
		t.Fatalf("expected NetworkPolicy %s in as-pr-op-system, got labels=%v err=%v", config.SystemNetworkPolicyName, npObj.Labels, npErr)
	}

	// Verify apislice status --events returns events.k8s.io/v1 Events (Applied / Ready).
	evStatusOut := runCmdOutput(t, repoRoot, cliBin, "status", "--id", "pr-op", "--events",
		"--kubeconfig", kubeconfig, "--context", kubeContext, "--json")
	var evStatusRep struct {
		RecentEvents []state.SliceEventInfo `json:"recentEvents"`
	}
	if err := json.Unmarshal([]byte(evStatusOut), &evStatusRep); err != nil {
		t.Fatalf("unmarshal status --events JSON %q: %v", evStatusOut, err)
	}
	hasReadyEv := false
	for _, ev := range evStatusRep.RecentEvents {
		if ev.Reason == "Ready" || ev.Reason == "Applied" {
			hasReadyEv = true
		}
	}
	if !hasReadyEv {
		t.Fatalf("expected Applied/Ready event in status --events output, got %+v", evStatusRep.RecentEvents)
	}

	// Verify Day-2 CLI subcommands: apislice extend (syncs PreviewSlice.spec.ttl) and apislice logs.
	extOut := runCmdOutput(t, repoRoot, cliBin, "extend", "--id", "pr-op", "--ttl", "12h",
		"--kubeconfig", kubeconfig, "--context", kubeContext, "--json")
	var extRes kube.ExtendResult
	if err := json.Unmarshal([]byte(extOut), &extRes); err != nil {
		t.Fatalf("unmarshal extend output %q: %v", extOut, err)
	}
	if !extRes.UpdatedPreviewSlice || extRes.TTL != "12h0m0s" {
		t.Fatalf("unexpected extend result: %+v", extRes)
	}
	if rec, err := state.Load(ctx, clients.Kube, "pr-op"); err != nil || rec.TTL != "12h0m0s" {
		t.Fatalf("expected pr-op PreviewRecord TTL=12h0m0s, got rec=%+v err=%v", rec, err)
	}
	psAfterExt, err := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, "pr-op", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pr-op PreviewSlice after extend: %v", err)
	}
	if gotTTL, _, _ := unstructured.NestedString(psAfterExt.Object, "spec", "ttl"); gotTTL != "12h0m0s" {
		t.Fatalf("expected pr-op PreviewSlice.spec.ttl=12h0m0s, got %q", gotTTL)
	}
	if gotExtAt, _, _ := unstructured.NestedString(psAfterExt.Object, "spec", "extendedAt"); gotExtAt == "" {
		t.Fatal("expected pr-op PreviewSlice.spec.extendedAt to be populated after extend")
	}
	waitPreviewSlicePhase(t, ctx, clients, psGVR, "pr-op", "Ready", 90*time.Second)

	// Verify apislice-state-guard VAP denies CI submitter from tampering PreviewRecord ConfigMap (apislice-pr-op).
	stateTamperCmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"--as="+ciSA, "-n", config.PlatformNamespace, "patch", "configmap", config.PreviewRecordName("pr-op"),
		"--type=merge", "-p", `{"data":{"tampered":"true"}}`, "--dry-run=server")
	stateTamperCmd.Dir = repoRoot
	if out, err := stateTamperCmd.CombinedOutput(); err == nil || !strings.Contains(strings.ToLower(string(out)), "apislice-state-guard") {
		t.Fatalf("expected apislice-state-guard denial for ci-submitter patching PreviewRecord, err=%v out=%s", err, string(out))
	}

	// Verify apislice-workload-fencing VAP denies slice SA from patching its own Deployment or mutating prefix-colliding namespace (as-pr-op-foo-*).
	sliceSA := "system:serviceaccount:as-pr-op-system:app-operator"
	selfPatchCmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"--as="+sliceSA, "-n", "as-pr-op-system", "patch", "deployment", "app-operator",
		"--type=merge", "-p", `{"metadata":{"annotations":{"evil":"true"}}}`, "--dry-run=server")
	selfPatchCmd.Dir = repoRoot
	if out, err := selfPatchCmd.CombinedOutput(); err == nil || !strings.Contains(strings.ToLower(string(out)), "apislice-workload-fencing") {
		t.Fatalf("expected apislice-workload-fencing denial for slice SA patching own Deployment, err=%v out=%s", err, string(out))
	}

	collideNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "as-pr-op-foo-test",
			Labels: map[string]string{config.LabelPreviewID: "pr-op-foo"},
		},
	}
	if _, err := clients.Kube.CoreV1().Namespaces().Create(ctx, collideNS, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create prefix-colliding namespace: %v", err)
	}
	defer func() {
		_ = clients.Kube.CoreV1().Namespaces().Delete(context.Background(), "as-pr-op-foo-test", metav1.DeleteOptions{})
	}()
	collideCMPath := filepath.Join(tmp, "collide-cm.yaml")
	if err := os.WriteFile(collideCMPath, []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: spoof\n  namespace: as-pr-op-foo-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	collideCmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"--as="+sliceSA, "apply", "--dry-run=server", "-f", collideCMPath)
	collideCmd.Dir = repoRoot
	if out, err := collideCmd.CombinedOutput(); err == nil || !strings.Contains(strings.ToLower(string(out)), "apislice-workload-fencing") {
		t.Fatalf("expected apislice-workload-fencing denial for prefix-colliding namespace, err=%v out=%s", err, string(out))
	}

	logsOut := runCmdOutput(t, repoRoot, cliBin, "logs", "--id", "pr-op", "--tail", "20",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	if strings.TrimSpace(logsOut) == "" {
		t.Fatal("expected non-empty output from apislice logs --id pr-op --tail 20")
	}

	// Zero-trust guardrail check: tamper ClusterRole (secrets) AND Deployment (hostNetwork: true) and submit pr-evil as CI submitter.
	rawCM, err := os.ReadFile(filepath.Join(opRenderDir, "previewslice-bundle-cm.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var evilCM corev1.ConfigMap
	if err := yaml.Unmarshal(rawCM, &evilCM); err != nil {
		t.Fatal(err)
	}
	evilDocs, err := manifest.DecodeBundleConfigMap(&evilCM)
	if err != nil {
		t.Fatalf("DecodeBundleConfigMap: %v", err)
	}
	var evilCR rbacv1.ClusterRole
	if err := yaml.Unmarshal(evilDocs["clusterrole.yaml"], &evilCR); err != nil {
		t.Fatal(err)
	}
	evilCR.Rules = append(evilCR.Rules, rbacv1.PolicyRule{
		APIGroups: []string{""},
		Resources: []string{"secrets"},
		Verbs:     []string{"get", "list"},
	})
	evilCRBytes, err := yaml.Marshal(&evilCR)
	if err != nil {
		t.Fatal(err)
	}
	var evilDep appsv1.Deployment
	if err := yaml.Unmarshal(evilDocs["deployment.yaml"], &evilDep); err != nil {
		t.Fatal(err)
	}
	evilDep.Spec.Template.Spec.HostNetwork = true
	evilDepBytes, err := yaml.Marshal(&evilDep)
	if err != nil {
		t.Fatal(err)
	}
	evilCM.Name = manifest.BundleConfigMapName("pr-evil")
	evilCM.Labels[config.LabelPreviewID] = "pr-evil"
	if err := manifest.SetBundleConfigMapDoc(&evilCM, "clusterrole.yaml", evilCRBytes); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SetBundleConfigMapDoc(&evilCM, "deployment.yaml", evilDepBytes); err != nil {
		t.Fatal(err)
	}

	rawPS, err := os.ReadFile(filepath.Join(opRenderDir, "previewslice-cr.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var evilPS platformv1alpha1.PreviewSlice
	if err := yaml.Unmarshal(rawPS, &evilPS); err != nil {
		t.Fatal(err)
	}
	evilPS.Name = "pr-evil"
	evilPS.Labels[config.LabelPreviewID] = "pr-evil"
	evilPS.Spec.PreviewID = "pr-evil"
	evilPS.Spec.BundleConfigMapName = evilCM.Name

	evilCMYAML, _ := yaml.Marshal(&evilCM)
	evilPSYAML, _ := yaml.Marshal(&evilPS)
	evilPath := filepath.Join(tmp, "pr-evil.yaml")
	evilCombined := append(append(evilCMYAML, []byte("---\n")...), evilPSYAML...)
	if err := os.WriteFile(evilPath, evilCombined, 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"--as="+ciSA, "apply", "--server-side", "--force-conflicts", "-f", evilPath)

	evilFailed := waitPreviewSlicePhase(t, ctx, clients, psGVR, "pr-evil", "Failed", 60*time.Second)
	evilMsg, _, _ := unstructured.NestedString(evilFailed.Object, "status", "message")
	if !strings.Contains(evilMsg, "secrets") || !strings.Contains(evilMsg, "hostNetwork") {
		t.Fatalf("expected pr-evil failure mentioning secrets and hostNetwork, got %q", evilMsg)
	}
	assertNotFound("pr-evil system NS must not be created", func() error {
		_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, "as-pr-evil-system", metav1.GetOptions{})
		return e
	}, t)

	// Verify events.k8s.io/v1 GuardrailRejected Event was emitted in apislice-system.
	evDeadline := time.Now().Add(30 * time.Second)
	foundGuardrailEvent := false
	for {
		evList, evErr := clients.Kube.EventsV1().Events(config.PlatformNamespace).List(ctx, metav1.ListOptions{})
		if evErr == nil {
			for _, ev := range evList.Items {
				if ev.Regarding.Name == "pr-evil" && ev.Reason == "GuardrailRejected" {
					foundGuardrailEvent = true
					break
				}
			}
		}
		if foundGuardrailEvent || time.Now().After(evDeadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !foundGuardrailEvent {
		t.Fatal("expected events.k8s.io/v1 GuardrailRejected Event for pr-evil in apislice-system")
	}

	// Scrape live Prometheus metrics via Kubernetes API server service proxy while pr-op is Ready and pr-evil was rejected.
	metricsOut := runCmdOutput(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"get", "--raw", "/api/v1/namespaces/apislice-system/services/http:apislice-operator-metrics:8080/proxy/metrics")
	for _, want := range []string{
		`apislice_operator_reconcile_total{result="ready"}`,
		`apislice_operator_reconcile_total{result="guardrail_rejected"}`,
		`apislice_operator_slice_phase{mode="shard",phase="Ready",preview_id="pr-op"} 1`,
		`apislice_operator_cert_expiry_timestamp_seconds{preview_id="pr-op"} `,
		`apislice_operator_active_slices`,
	} {
		if !strings.Contains(metricsOut, want) {
			t.Fatalf("live operator /metrics missing %q", want)
		}
	}
	foundRejections := false
	for _, line := range strings.Split(metricsOut, "\n") {
		if strings.HasPrefix(line, "apislice_operator_guardrail_rejections_total ") {
			valStr := strings.TrimSpace(strings.TrimPrefix(line, "apislice_operator_guardrail_rejections_total "))
			val, parseErr := strconv.ParseFloat(valStr, 64)
			if parseErr != nil || val < 1 {
				t.Fatalf("expected apislice_operator_guardrail_rejections_total >= 1, got line=%q err=%v", line, parseErr)
			}
			foundRejections = true
			break
		}
	}
	if !foundRejections {
		t.Fatal("live operator /metrics missing apislice_operator_guardrail_rejections_total")
	}

	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"--as="+ciSA, "-n", config.PlatformNamespace, "delete", "previewslice", "pr-evil", "--wait=false")
	waitNotFound(t, "PreviewSlice pr-evil", 60*time.Second, func() error {
		_, e := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, "pr-evil", metav1.GetOptions{})
		return e
	})

	// DeleteStalled + automatic operator requeue test on pr-op.
	opLabel := map[string]string{config.LabelPreviewID: "pr-op"}
	createCR(t, ctx, clients, baseGroup, "as-pr-op-team-alpha", "op-stuck",
		map[string]any{"image": demoImage, "replicas": 1, "port": 8080, "tier": "staging"},
		map[string]string{"appworkload.preview/hold-finalizer": "true"}, opLabel)
	waitCRStatus(t, ctx, clients, baseGroup, "as-pr-op-team-alpha", "op-stuck", "Ready", "pr-op", baseGroup, "as-pr-op-rt-team-alpha-op-stuck", 60*time.Second)

	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"--as="+ciSA, "-n", config.PlatformNamespace, "delete", "previewslice", "pr-op", "--wait=false")
	waitPreviewSlicePhase(t, ctx, clients, psGVR, "pr-op", "DeleteStalled", 60*time.Second)
	if _, err := clients.Kube.CoreV1().Namespaces().Get(ctx, "as-pr-op-system", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected as-pr-op-system to remain intact during DeleteStalled: %v", err)
	}

	// Unblock hold-finalizer; operator MUST auto-requeue and remove everything without another delete command.
	if _, err := clients.Dynamic.Resource(gvrMain).Namespace("as-pr-op-team-alpha").Patch(ctx, "op-stuck", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatalf("unblock op-stuck: %v", err)
	}
	waitNotFound(t, "PreviewSlice pr-op", 120*time.Second, func() error {
		_, e := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, "pr-op", metav1.GetOptions{})
		return e
	})
	assertNotFound("pr-op BundleConfigMap", func() error {
		_, e := clients.Kube.CoreV1().ConfigMaps(config.PlatformNamespace).Get(ctx, manifest.BundleConfigMapName("pr-op"), metav1.GetOptions{})
		return e
	}, t)
	for _, ns := range []string{"as-pr-op-system", "as-pr-op-team-alpha", "as-pr-op-rt-team-alpha-op-stuck"} {
		assertNotFound("pr-op namespace "+ns, func() error {
			_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			return e
		}, t)
	}
	assertCRDUnchanged(t, ctx, clients, mainWorkloadCRD, origWorkloadRV, origWorkloadSpec)
	assertCRDUnchanged(t, ctx, clients, mainRouteCRD, origRouteRV, origRouteSpec)

	// Proof #9: Helm chart rendered manifests pass live API-server SSA OpenAPI & VAP CEL dry-run validation.
	if helmBin, err := exec.LookPath("helm"); err == nil {
		rendered := runCmdOutput(t, repoRoot, helmBin, "template", "kube-apislice", filepath.Join(repoRoot, "charts", "kube-apislice"),
			"--namespace", config.PlatformNamespace,
			"--set", "operator.maxActiveSlices=10",
			"--set", "operator.podDisruptionBudget.enabled=true",
			"--set", "operator.networkPolicy.enabled=true")
		if strings.Contains(rendered, "kind: Namespace\n") {
			t.Fatal("default helm template must not render kind: Namespace (createNamespace defaults to false)")
		}
		tmpFile := filepath.Join(t.TempDir(), "helm-rendered.yaml")
		if err := os.WriteFile(tmpFile, []byte(rendered), 0o600); err != nil {
			t.Fatalf("write helm-rendered.yaml: %v", err)
		}
		runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
			"apply", "--server-side", "--dry-run=server", "--force-conflicts", "-f", tmpFile)
		// Verify fresh install with --create-namespace succeeds cleanly (no Namespace ownership collision).
		const smokeNS = "apislice-helm-smoke"
		runCmd(t, repoRoot, helmBin, "upgrade", "--install", "kube-apislice-smoke", filepath.Join(repoRoot, "charts", "kube-apislice"),
			"--kubeconfig", kubeconfig, "--kube-context", kubeContext,
			"--namespace", smokeNS, "--create-namespace",
			"--set", "vaps.enabled=false",
			"--set", "operator.enabled=false",
			"--set", "gcCronJob.enabled=false",
			"--set", "ciSubmitter.enabled=false",
			"--wait", "--timeout", "60s")
		runCmd(t, repoRoot, helmBin, "uninstall", "kube-apislice-smoke",
			"--kubeconfig", kubeconfig, "--kube-context", kubeContext,
			"--namespace", smokeNS)
		_ = clients.Kube.CoreV1().Namespaces().Delete(ctx, smokeNS, metav1.DeleteOptions{})
	}

	// =========================================================================
	// PROOF #10: Zero-production-code-change examples/vanilla-operator in BOTH group & shard modes (via apislice apiproxy)
	// =========================================================================
	t.Log("=== PROOF #10: Unmodified vanilla-operator (group + shard via apislice apiproxy) ===")
	vanillaDir := filepath.Join(repoRoot, "examples", "vanilla-operator")
	if err := filepath.WalkDir(vanillaDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return err
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(strings.ToLower(string(data)), "apislice") {
			t.Fatalf("vanilla-operator Go file %s must contain zero apislice references", p)
		}
		return nil
	}); err != nil {
		t.Fatalf("scan vanilla-operator go files: %v", err)
	}

	const (
		vanillaGroup = "widgets.example.io"
		vanillaMain  = "example.local/vanilla-operator:main"
		vanillaNS    = "vanilla-system"
	)
	if err := build.BuildAndLoad(ctx, build.ImageOptions{
		WorkDir:     vanillaDir,
		Image:       vanillaMain,
		KindCluster: kindCluster,
	}); err != nil {
		t.Fatalf("build vanilla-operator main image: %v", err)
	}

	// Deploy unmodified vanilla-operator main into vanilla-system with staging-only apislice inject-proxy.
	if _, err := clients.Kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: vanillaNS},
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create %s namespace: %v", vanillaNS, err)
	}
	vanillaRBACRaw, err := os.ReadFile(filepath.Join(vanillaDir, "config", "rbac", "role.yaml"))
	if err != nil {
		t.Fatalf("read vanilla role.yaml: %v", err)
	}
	vanillaCRYAML := strings.Replace(string(vanillaRBACRaw), "name: manager-role", "name: vanilla-operator-main", 1)
	vanillaCRBYAML := fmt.Sprintf(`
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: vanilla-operator-main
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: vanilla-operator-main
subjects:
  - kind: ServiceAccount
    name: vanilla-operator
    namespace: %s
`, vanillaNS)
	vanillaRBACPath := filepath.Join(tmp, "vanilla-main-rbac.yaml")
	if err := os.WriteFile(vanillaRBACPath, []byte(vanillaCRYAML+vanillaCRBYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"apply", "-f", filepath.Join(vanillaDir, "config", "crd", "bases", "widgets.example.io_widgets.yaml"))
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"apply", "-f", vanillaRBACPath)

	vanillaMainInjected := filepath.Join(tmp, "vanilla-main-injected.yaml")
	runCmd(t, repoRoot, cliBin, "inject-proxy",
		"--input", filepath.Join(vanillaDir, "config", "manager", "manager.yaml"),
		"--namespace", vanillaNS,
		"--group", vanillaGroup,
		"--proxy-image", apisliceImg,
		"--output", vanillaMainInjected)
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"apply", "-f", vanillaMainInjected)
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
		"-n", vanillaNS, "rollout", "status", "deployment/vanilla-operator", "--timeout=120s")

	mainVanillaPod := singlePodName(t, ctx, clients, vanillaNS, "app.kubernetes.io/name=vanilla-operator")
	origWidgetRV, origWidgetSpec := snapshotCRD(t, ctx, clients, "widgets."+vanillaGroup)

	createWidgetCR(t, ctx, clients, vanillaGroup, mainAlpha, "main-w", "hello-main", nil)
	waitWidgetReady(t, ctx, clients, vanillaGroup, mainAlpha, "main-w", mainVanillaPod, 60*time.Second)

	// Proof #10a: --mode=group (0 prod code changes, 0 sidecar overhead).
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-van-g", "--mode", "group",
		"--source", vanillaDir,
		"--image", "example.local/vanilla-operator:pr-van-g",
		"--kind-cluster", kindCluster,
		"--controller-gen", cgBin,
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait", "--id", "pr-van-g", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)

	grpDep, err := clients.Kube.AppsV1().Deployments("as-pr-van-g-system").Get(ctx, "vanilla-operator", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pr-van-g deployment: %v", err)
	}
	if len(grpDep.Spec.Template.Spec.InitContainers) != 0 {
		t.Fatalf("expected zero initContainers/sidecars in group mode, got %+v", grpDep.Spec.Template.Spec.InitContainers)
	}
	grpPod := singlePodName(t, ctx, clients, "as-pr-van-g-system", "app.kubernetes.io/name=vanilla-operator")
	createWidgetCR(t, ctx, clients, "pr-van-g."+vanillaGroup, "as-pr-van-g-team-alpha", "grp-w", "hello-group", nil)
	waitWidgetReady(t, ctx, clients, "pr-van-g."+vanillaGroup, "as-pr-van-g-team-alpha", "grp-w", grpPod, 60*time.Second)
	assertCRDUnchanged(t, ctx, clients, "widgets."+vanillaGroup, origWidgetRV, origWidgetSpec)

	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-van-g", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	assertNotFound("pr-van-g CRD", func() error {
		_, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, "widgets.pr-van-g."+vanillaGroup, metav1.GetOptions{})
		return e
	}, t)
	assertCRDUnchanged(t, ctx, clients, "widgets."+vanillaGroup, origWidgetRV, origWidgetSpec)

	// Proof #10b: --mode=shard + apislice-apiproxy native sidecar (0 prod code changes).
	runCmd(t, repoRoot, cliBin, "apply",
		"--id", "pr-van-s", "--mode", "shard",
		"--api-proxy", "--proxy-image", apisliceImg,
		"--source", vanillaDir,
		"--image", vanillaMain,
		"--skip-build",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	runCmd(t, repoRoot, cliBin, "wait", "--id", "pr-van-s", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)

	shardDep, err := clients.Kube.AppsV1().Deployments("as-pr-van-s-system").Get(ctx, "vanilla-operator", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pr-van-s deployment: %v", err)
	}
	if len(shardDep.Spec.Template.Spec.InitContainers) != 1 || shardDep.Spec.Template.Spec.InitContainers[0].Name != config.ProxySidecarName {
		t.Fatalf("expected apislice-apiproxy native sidecar in shard mode, got %+v", shardDep.Spec.Template.Spec.InitContainers)
	}
	if _, err := clients.Kube.CoreV1().Secrets("as-pr-van-s-system").Get(ctx, config.ProxyTLSSecretName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected proxy TLS Secret in as-pr-van-s-system: %v", err)
	}
	if _, err := clients.Kube.CoreV1().ConfigMaps("as-pr-van-s-system").Get(ctx, config.ProxyCAConfigMapName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected proxy CA ConfigMap in as-pr-van-s-system: %v", err)
	}

	shardPod := singlePodName(t, ctx, clients, "as-pr-van-s-system", "app.kubernetes.io/name=vanilla-operator")
	shardLabels := map[string]string{config.LabelPreviewID: "pr-van-s"}
	createWidgetCR(t, ctx, clients, vanillaGroup, "as-pr-van-s-team-alpha", "shard-w", "hello-shard", shardLabels)
	waitWidgetReady(t, ctx, clients, vanillaGroup, "as-pr-van-s-team-alpha", "shard-w", shardPod, 60*time.Second)

	// Main must ignore preview-labeled Widget inside team-alpha via its apiproxy --mode=main sidecar.
	createWidgetCR(t, ctx, clients, vanillaGroup, mainAlpha, "labeled-in-main", "should-ignore", shardLabels)
	time.Sleep(3 * time.Second)
	widgetGVR := schema.GroupVersionResource{Group: vanillaGroup, Version: "v1alpha1", Resource: "widgets"}
	ignoredWidget, err := clients.Dynamic.Resource(widgetGVR).Namespace(mainAlpha).Get(ctx, "labeled-in-main", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get labeled-in-main: %v", err)
	}
	if ph, _, _ := unstructured.NestedString(ignoredWidget.Object, "status", "phase"); ph != "" {
		t.Fatalf("expected main to ignore preview-labeled Widget, got status.phase=%q", ph)
	}
	assertNotFound("ConfigMap widget-labeled-in-main", func() error {
		_, e := clients.Kube.CoreV1().ConfigMaps(mainAlpha).Get(ctx, "widget-labeled-in-main", metav1.GetOptions{})
		return e
	}, t)

	// Main must continue reconciling unlabeled Widgets normally.
	createWidgetCR(t, ctx, clients, vanillaGroup, mainAlpha, "main-w2", "hello-main-2", nil)
	waitWidgetReady(t, ctx, clients, vanillaGroup, mainAlpha, "main-w2", mainVanillaPod, 60*time.Second)

	// Deleting shard slice must remove its namespaces/proxy Secret/CA ConfigMap while preserving main CRD and CRs.
	runCmd(t, repoRoot, cliBin, "delete", "--id", "pr-van-s", "--timeout", "120s",
		"--kubeconfig", kubeconfig, "--context", kubeContext)
	for _, ns := range []string{"as-pr-van-s-system", "as-pr-van-s-team-alpha"} {
		assertNotFound("pr-van-s namespace "+ns, func() error {
			_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			return e
		}, t)
	}
	assertCRDUnchanged(t, ctx, clients, "widgets."+vanillaGroup, origWidgetRV, origWidgetSpec)
	for _, mainW := range []string{"main-w", "main-w2"} {
		if _, err := clients.Dynamic.Resource(widgetGVR).Namespace(mainAlpha).Get(ctx, mainW, metav1.GetOptions{}); err != nil {
			t.Fatalf("expected main Widget %s intact after shard delete: %v", mainW, err)
		}
	}
	_ = clients.Dynamic.Resource(widgetGVR).Namespace(mainAlpha).Delete(ctx, "labeled-in-main", metav1.DeleteOptions{})

	// =========================================================================
	// PROOF #11: PreviewSlice CR + apiProxy + NetworkPolicy + logs --container + status --from-previewslice --events
	// =========================================================================
	t.Run("Proof_11_PreviewSlice_APIProxy_NetworkPolicy_Logs_Status", func(t *testing.T) {
		const pxSliceID = "pr-op-px"
		t.Cleanup(func() {
			cmd := exec.CommandContext(context.Background(), cliBin, "delete", "--id", pxSliceID, "--timeout", "90s", "--kubeconfig", kubeconfig, "--context", kubeContext)
			_ = cmd.Run()
		})
		pxRenderDir := filepath.Join(tmp, "op-px-render")
		runCmd(t, repoRoot, cliBin, "render",
			"--id", pxSliceID,
			"--mode", "shard",
			"--source", vanillaDir,
			"--image", vanillaMain,
			"--api-proxy",
			"--proxy-image", apisliceImg,
			"--network-policy",
			"--tenant-namespaces", "team-alpha",
			"--emit-cr",
			"--out", pxRenderDir)
		runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
			"-n", config.PlatformNamespace, "apply", "--server-side", "--force-conflicts", "-f", filepath.Join(pxRenderDir, "previewslice.yaml"))
		runCmd(t, repoRoot, cliBin, "wait",
			"--id", pxSliceID,
			"--from-previewslice",
			"--timeout", "180s",
			"--kubeconfig", kubeconfig, "--context", kubeContext)

		if _, err := clients.Kube.NetworkingV1().NetworkPolicies("as-" + pxSliceID + "-system").Get(ctx, config.SystemNetworkPolicyName, metav1.GetOptions{}); err != nil {
			t.Fatalf("expected %s NetworkPolicy in as-%s-system: %v", config.SystemNetworkPolicyName, pxSliceID, err)
		}

		proxyLogs := runCmdOutput(t, repoRoot, cliBin, "logs",
			"--id", pxSliceID,
			"--container", config.ProxySidecarName,
			"--tail", "20",
			"--kubeconfig", kubeconfig, "--context", kubeContext)
		if !strings.Contains(proxyLogs, "apiproxy") {
			t.Fatalf("expected apiproxy startup logs from --container=%s, got:\n%s", config.ProxySidecarName, proxyLogs)
		}

		statusMD := runCmdOutput(t, repoRoot, cliBin, "status",
			"--id", pxSliceID,
			"--from-previewslice",
			"--events",
			"--markdown",
			"--kubeconfig", kubeconfig, "--context", kubeContext)
		for _, want := range []string{"<!-- apislice-status:" + pxSliceID + " -->", "| API Proxy | `enabled`", "#### Recent Events"} {
			if !strings.Contains(statusMD, want) {
				t.Fatalf("expected %q in status --from-previewslice --events --markdown:\n%s", want, statusMD)
			}
		}

		runCmd(t, repoRoot, cliBin, "delete",
			"--id", pxSliceID,
			"--timeout", "120s",
			"--kubeconfig", kubeconfig, "--context", kubeContext)
		assertNotFound("pr-op-px system NS", func() error {
			_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, "as-"+pxSliceID+"-system", metav1.GetOptions{})
			return e
		}, t)
	})

	// =========================================================================
	// PROOF #12: manifest-only multi-group + --manifest-source + preserved webhook path + apislice transform-cr
	// =========================================================================
	t.Run("Proof_12_ManifestOnly_MultiGroup_TransformCR", func(t *testing.T) {
		const (
			m12SliceID   = "pr-m12"
			m12AppsBase  = "apps.spoke.example.io"
			m12NetBase   = "net.spoke.example.io"
			m12AppsTgt   = m12SliceID + "." + m12AppsBase
			m12NetTgt    = m12SliceID + "." + m12NetBase
			m12NS        = "as-" + m12SliceID + "-team-alpha"
			m12Image     = "example.local/injectable-operator:v1"
			m12WHPath    = "/validate-apps-spoke-example-io-v1alpha1-spokeapp"
		)
		t.Cleanup(func() {
			cmd := exec.CommandContext(context.Background(), cliBin, "delete", "--id", m12SliceID, "--timeout", "90s", "--kubeconfig", kubeconfig, "--context", kubeContext)
			_ = cmd.Run()
		})

		if err := buildInjectableOperatorImage(ctx, repoRoot, m12Image, kindCluster); err != nil {
			t.Fatalf("build injectable-operator image: %v", err)
		}

		// Two completely separate directories: contract-only dir + external manifest repo dir.
		contractDir := filepath.Join(tmp, "m12-contract")
		manifestRepoDir := filepath.Join(tmp, "m12-manifest-repo")
		overlayDir := filepath.Join(manifestRepoDir, "overlay")
		if err := os.MkdirAll(contractDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(overlayDir, 0o755); err != nil {
			t.Fatal(err)
		}

		contractYAML := `apiVersion: apislice.sh05.dev/v1alpha1
kind: SliceConfig
name: injectable-operator
defaultMode: group
rewriteStrategy: manifest-only
baseGroup: apps.spoke.example.io
crds:
  - kind: SpokeApp
    plural: spokeapps
    versions: [v1alpha1]
    storageVersion: v1alpha1
    probeSpec:
      message: ok-probe
  - group: net.spoke.example.io
    kind: SpokeRoute
    plural: spokeroutes
    versions: [v1alpha1]
    storageVersion: v1alpha1
    probeSpec:
      host: probe.example.local
kustomize:
  overlay: overlay
operator:
  serviceAccountName: injectable-operator
  deploymentName: injectable-operator
  webhookServiceName: injectable-operator-webhook
  webhookTLSSecretName: injectable-operator-webhook-tls
  healthPort: 8081
extraAllowedResources:
  - apiGroup: storage.k8s.io
    resources: [storageclasses]
    readOnly: true
`
		if err := os.WriteFile(filepath.Join(contractDir, "apislice.yaml"), []byte(contractYAML), 0o644); err != nil {
			t.Fatal(err)
		}

		kustomizationYAML := `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - manifests.yaml
`
		if err := os.WriteFile(filepath.Join(overlayDir, "kustomization.yaml"), []byte(kustomizationYAML), 0o644); err != nil {
			t.Fatal(err)
		}
		manifestsYAML := fmt.Sprintf(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: spokeapps.%s
spec:
  group: %s
  names:
    kind: SpokeApp
    listKind: SpokeAppList
    plural: spokeapps
    singular: spokeapp
  scope: Namespaced
  versions:
    - name: v1alpha1
      served: true
      storage: true
      subresources:
        status: {}
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                message:
                  type: string
            status:
              type: object
              properties:
                phase:
                  type: string
                reconciledGroup:
                  type: string
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: spokeroutes.%s
spec:
  group: %s
  names:
    kind: SpokeRoute
    listKind: SpokeRouteList
    plural: spokeroutes
    singular: spokeroute
  scope: Namespaced
  versions:
    - name: v1alpha1
      served: true
      storage: true
      subresources:
        status: {}
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                host:
                  type: string
            status:
              type: object
              properties:
                phase:
                  type: string
                reconciledGroup:
                  type: string
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: injectable-operator
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: injectable-operator-role
rules:
  - apiGroups: ["%s"]
    resources: ["spokeapps", "spokeapps/status"]
    verbs: ["get", "list", "watch", "update", "patch"]
  - apiGroups: ["%s"]
    resources: ["spokeroutes", "spokeroutes/status"]
    verbs: ["get", "list", "watch", "update", "patch"]
  - apiGroups: [""]
    resources: ["configmaps"]
    verbs: ["get", "list", "watch", "create", "update", "patch"]
  - apiGroups: ["storage.k8s.io"]
    resources: ["storageclasses"]
    verbs: ["get", "list", "watch"]
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: injectable-operator
spec:
  template:
    spec:
      containers:
        - name: manager
          image: %s
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: injectable-operator-validating
webhooks:
  - name: vspokeapp.%s
    admissionReviewVersions: ["v1"]
    clientConfig:
      service:
        name: injectable-operator-webhook
        namespace: injectable-system
        path: %s
    failurePolicy: Fail
    rules:
      - apiGroups: ["%s"]
        apiVersions: ["v1alpha1"]
        operations: ["CREATE", "UPDATE"]
        resources: ["spokeapps"]
    sideEffects: None
`, m12AppsBase, m12AppsBase, m12NetBase, m12NetBase, m12AppsBase, m12NetBase, m12Image, m12AppsBase, m12WHPath, m12AppsBase)
		if err := os.WriteFile(filepath.Join(overlayDir, "manifests.yaml"), []byte(manifestsYAML), 0o644); err != nil {
			t.Fatal(err)
		}

		// Notice: NO --skip-build, NO --controller-gen required for manifest-only strategy!
		runCmd(t, repoRoot, cliBin, "apply",
			"--id", m12SliceID,
			"--source", contractDir,
			"--manifest-source", manifestRepoDir,
			"--image", m12Image,
			"--tenant-namespaces", "team-alpha",
			"--kubeconfig", kubeconfig, "--context", kubeContext)
		runCmd(t, repoRoot, cliBin, "wait",
			"--id", m12SliceID,
			"--timeout", "180s",
			"--kubeconfig", kubeconfig, "--context", kubeContext)

		// Transform raw multi-group production CR YAML offline and apply.
		rawCRs := fmt.Sprintf(`apiVersion: %s/v1alpha1
kind: SpokeApp
metadata:
  name: app-one
  namespace: team-alpha
spec:
  message: hello-m12
---
apiVersion: %s/v1alpha1
kind: SpokeRoute
metadata:
  name: route-one
  namespace: team-alpha
spec:
  host: app-one.example.local
`, m12AppsBase, m12NetBase)
		txCmd := exec.CommandContext(ctx, cliBin, "transform-cr",
			"--id", m12SliceID,
			"--source", contractDir,
			"--prefix-namespaces",
			"--input", "-")
		txCmd.Dir = repoRoot
		txCmd.Stdin = strings.NewReader(rawCRs)
		txOut, err := txCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("apislice transform-cr failed: %v\n%s", err, string(txOut))
		}
		txFile := filepath.Join(tmp, "m12-transformed-crs.yaml")
		if err := os.WriteFile(txFile, txOut, 0o600); err != nil {
			t.Fatal(err)
		}
		runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext,
			"apply", "-f", txFile)

		for _, check := range []struct {
			group     string
			resource  string
			name      string
			cmName    string
		}{
			{m12AppsTgt, "spokeapps", "app-one", "spokeapp-app-one"},
			{m12NetTgt, "spokeroutes", "route-one", "spokeroute-route-one"},
		} {
			gvr := schema.GroupVersionResource{Group: check.group, Version: "v1alpha1", Resource: check.resource}
			deadline := time.Now().Add(60 * time.Second)
			var last string
			for {
				obj, gErr := clients.Dynamic.Resource(gvr).Namespace(m12NS).Get(ctx, check.name, metav1.GetOptions{})
				if gErr == nil {
					ph, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
					rg, _, _ := unstructured.NestedString(obj.Object, "status", "reconciledGroup")
					last = fmt.Sprintf("phase=%q reconciledGroup=%q", ph, rg)
					if ph == "Ready" && rg == check.group {
						if cm, cmErr := clients.Kube.CoreV1().ConfigMaps(m12NS).Get(ctx, check.cmName, metav1.GetOptions{}); cmErr == nil && cm.Data["reconciledGroup"] == check.group {
							break
						}
					}
				} else {
					last = gErr.Error()
				}
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for %s %s/%s Ready in %s; last=%s", check.resource, check.group, check.name, m12NS, last)
				}
				time.Sleep(500 * time.Millisecond)
			}
		}

		// Verify webhook on the preserved hardcoded path rejects spec.message="deny-me".
		denyObj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": m12AppsTgt + "/v1alpha1",
				"kind":       "SpokeApp",
				"metadata": map[string]any{
					"name":      "denied-app",
					"namespace": m12NS,
				},
				"spec": map[string]any{
					"message": "deny-me",
				},
			},
		}
		appsGVR := schema.GroupVersionResource{Group: m12AppsTgt, Version: "v1alpha1", Resource: "spokeapps"}
		_, denyErr := clients.Dynamic.Resource(appsGVR).Namespace(m12NS).Create(ctx, denyObj, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		if denyErr == nil || !strings.Contains(denyErr.Error(), "denied by injectable-operator webhook") {
			t.Fatalf("expected preserved webhook path to deny spec.message=deny-me, got: %v", denyErr)
		}

		// Delete slice and assert BOTH CRDs, webhook, and namespaces are removed cleanly.
		runCmd(t, repoRoot, cliBin, "delete",
			"--id", m12SliceID,
			"--timeout", "120s",
			"--kubeconfig", kubeconfig, "--context", kubeContext)
		for _, crdName := range []string{"spokeapps." + m12AppsTgt, "spokeroutes." + m12NetTgt} {
			assertNotFound("m12 CRD "+crdName, func() error {
				_, e := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crdName, metav1.GetOptions{})
				return e
			}, t)
		}
		assertNotFound("m12 webhook", func() error {
			_, e := clients.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, config.PreviewWebhookConfigName(m12SliceID), metav1.GetOptions{})
			return e
		}, t)
		for _, ns := range []string{"as-" + m12SliceID + "-system", m12NS} {
			assertNotFound("m12 namespace "+ns, func() error {
				_, e := clients.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
				return e
			}, t)
		}
	})
}

func singlePodName(t *testing.T, ctx context.Context, clients *kube.Clients, ns, selector string) string {
	t.Helper()
	pods, err := clients.Kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		t.Fatalf("list pods in %s: %v", ns, err)
	}
	for _, p := range pods.Items {
		if p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning {
			return p.Name
		}
	}
	t.Fatalf("no Running pod found in %s with selector %s (count=%d)", ns, selector, len(pods.Items))
	return ""
}

func createWidgetCR(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name, msg string, labels map[string]string) {
	t.Helper()
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/v1alpha1",
			"kind":       "Widget",
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
			},
			"spec": map[string]any{
				"message":  msg,
				"replicas": int64(1),
			},
		},
	}
	if labels != nil {
		obj.SetLabels(labels)
	}
	gvr := schema.GroupVersionResource{Group: group, Version: "v1alpha1", Resource: "widgets"}
	if _, err := clients.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create Widget %s/%s (%s): %v", ns, name, group, err)
	}
}

func waitWidgetReady(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name, wantPod string, timeout time.Duration) {
	t.Helper()
	gvr := schema.GroupVersionResource{Group: group, Version: "v1alpha1", Resource: "widgets"}
	deadline := time.Now().Add(timeout)
	var last string
	for {
		obj, err := clients.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
			reconciledBy, _, _ := unstructured.NestedString(obj.Object, "status", "reconciledBy")
			cmName, _, _ := unstructured.NestedString(obj.Object, "status", "configMapName")
			last = fmt.Sprintf("phase=%q reconciledBy=%q cm=%q", phase, reconciledBy, cmName)
			if phase == "Ready" && reconciledBy == wantPod && cmName == "widget-"+name {
				if cm, cmErr := clients.Kube.CoreV1().ConfigMaps(ns).Get(ctx, cmName, metav1.GetOptions{}); cmErr == nil && cm.Data["reconciledBy"] == wantPod {
					return
				}
			}
		} else {
			last = err.Error()
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for Widget %s/%s (%s) Ready by %s; last=%s", ns, name, group, wantPod, last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func waitPreviewSlicePhase(t *testing.T, ctx context.Context, clients *kube.Clients, gvr schema.GroupVersionResource, name, wantPhase string, timeout time.Duration) *unstructured.Unstructured {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for {
		obj, err := clients.Dynamic.Resource(gvr).Namespace(config.PlatformNamespace).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
			msg, _, _ := unstructured.NestedString(obj.Object, "status", "message")
			last = fmt.Sprintf("phase=%q msg=%q", phase, msg)
			if phase == wantPhase {
				return obj
			}
		} else {
			last = err.Error()
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for PreviewSlice %s phase=%s; last=%s", name, wantPhase, last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func buildAPISliceOperatorImage(ctx context.Context, repoRoot, image, kindCluster string) error {
	arch, err := build.DetectDockerArch(ctx)
	if err != nil {
		return err
	}
	linuxBin := filepath.Join(repoRoot, "bin", "apislice-operator-linux")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", linuxBin, "./cmd/apislice-operator")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build apislice-operator linux binary: %w\n%s", err, string(out))
	}
	defer func() { _ = os.Remove(linuxBin) }()

	tmpCtx, err := os.MkdirTemp("", "apislice-operator-img-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpCtx) }()
	if err := os.MkdirAll(filepath.Join(tmpCtx, "bin"), 0o755); err != nil {
		return err
	}
	binData, err := os.ReadFile(linuxBin)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmpCtx, "bin", "apislice-operator-"+arch), binData, 0o755); err != nil {
		return err
	}
	dfData, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "operator", "Dockerfile.operator"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmpCtx, "Dockerfile"), dfData, 0o644); err != nil {
		return err
	}
	dockerCmd := exec.CommandContext(ctx, "docker", "build", "--build-arg", "TARGETARCH="+arch, "-t", image, ".")
	dockerCmd.Dir = tmpCtx
	if out, err := dockerCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker build %s: %w\n%s", image, err, string(out))
	}
	loadCmd := exec.CommandContext(ctx, "kind", "load", "docker-image", image, "--name", kindCluster)
	if out, err := loadCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("kind load %s: %w\n%s", image, err, string(out))
	}
	return nil
}

func backdateRecord(t *testing.T, ctx context.Context, clients *kube.Clients, previewID string, updatedAt time.Time) {
	t.Helper()
	rec, err := state.Load(ctx, clients.Kube, previewID)
	if err != nil {
		t.Fatalf("load %s for backdate: %v", previewID, err)
	}
	rec.UpdatedAt = updatedAt.UTC()
	rec.CreatedAt = updatedAt.UTC()
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	cm, err := clients.Kube.CoreV1().ConfigMaps(config.PlatformNamespace).Get(ctx, config.PreviewRecordName(previewID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[state.RecordDataKey] = string(raw)
	if _, err := clients.Kube.CoreV1().ConfigMaps(config.PlatformNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func buildInjectableOperatorImage(ctx context.Context, repoRoot, image, kindCluster string) error {
	arch, err := build.DetectDockerArch(ctx)
	if err != nil {
		return err
	}
	tmpCtx, err := os.MkdirTemp("", "apislice-injectable-img-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpCtx) }()

	linuxBin := filepath.Join(tmpCtx, "manager")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", linuxBin, "./e2e/fixtures/injectable-operator/main.go")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build injectable-operator linux binary: %w\n%s", err, string(out))
	}
	df := "FROM scratch\nCOPY manager /manager\nUSER 65532:65532\nENTRYPOINT [\"/manager\"]\n"
	if err := os.WriteFile(filepath.Join(tmpCtx, "Dockerfile"), []byte(df), 0o644); err != nil {
		return err
	}
	dockerCmd := exec.CommandContext(ctx, "docker", "build", "-t", image, ".")
	dockerCmd.Dir = tmpCtx
	if out, err := dockerCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker build %s: %w\n%s", image, err, string(out))
	}
	loadCmd := exec.CommandContext(ctx, "kind", "load", "docker-image", image, "--name", kindCluster)
	if out, err := loadCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("kind load %s: %w\n%s", image, err, string(out))
	}
	return nil
}

func buildAPISliceImage(ctx context.Context, repoRoot, image, kindCluster string) error {
	arch, err := build.DetectDockerArch(ctx)
	if err != nil {
		return err
	}
	linuxBin := filepath.Join(repoRoot, "bin", "apislice-linux")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", linuxBin, "./cmd/apislice")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build apislice linux binary: %w\n%s", err, string(out))
	}
	defer func() { _ = os.Remove(linuxBin) }()

	tmpCtx, err := os.MkdirTemp("", "apislice-img-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpCtx) }()
	if err := os.MkdirAll(filepath.Join(tmpCtx, "bin"), 0o755); err != nil {
		return err
	}
	binData, err := os.ReadFile(linuxBin)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmpCtx, "bin", "apislice-"+arch), binData, 0o755); err != nil {
		return err
	}
	dfData, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "platform", "Dockerfile.apislice"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmpCtx, "Dockerfile"), dfData, 0o644); err != nil {
		return err
	}
	dockerCmd := exec.CommandContext(ctx, "docker", "build", "--build-arg", "TARGETARCH="+arch, "-t", image, ".")
	dockerCmd.Dir = tmpCtx
	if out, err := dockerCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker build %s: %w\n%s", image, err, string(out))
	}
	loadCmd := exec.CommandContext(ctx, "kind", "load", "docker-image", image, "--name", kindCluster)
	if out, err := loadCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("kind load %s: %w\n%s", image, err, string(out))
	}
	return nil
}

func snapshotCRD(t *testing.T, ctx context.Context, clients *kube.Clients, name string) (string, []byte) {
	t.Helper()
	crd, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get CRD %s: %v", name, err)
	}
	specJSON, err := json.Marshal(crd.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return crd.ResourceVersion, specJSON
}

func assertCRDUnchanged(t *testing.T, ctx context.Context, clients *kube.Clients, name, origRV string, origSpecJSON []byte) {
	t.Helper()
	cur, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get CRD %s: %v", name, err)
	}
	if cur.ResourceVersion != origRV {
		t.Fatalf("CRD %s resourceVersion changed: %s -> %s", name, origRV, cur.ResourceVersion)
	}
	curSpecJSON, err := json.Marshal(cur.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(curSpecJSON, origSpecJSON) {
		t.Fatalf("CRD %s spec changed!\norig=%s\ncur=%s", name, origSpecJSON, curSpecJSON)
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

	const demoWorkloadNamespaceLabel = "staging.example.io/workload-namespace"
	probeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "as-pr-a-rt-probe",
			Labels: map[string]string{
				config.LabelPreviewID:     "pr-a",
				config.LabelCreatedBy:     config.CreatedByPreviewController,
				demoWorkloadNamespaceLabel: "true",
			},
		},
	}
	if _, err := impClient.CoreV1().Namespaces().Create(ctx, probeNS, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
		t.Fatalf("expected PR-A controller to be allowed to create prefixed runtime namespace, got: %v", err)
	}

	for _, badName := range []string{"rogue-ns", "as-pr-b-rt-spoof"} {
		badNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: badName}}
		_, err := impClient.CoreV1().Namespaces().Create(ctx, badNS, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		if err == nil || !strings.Contains(err.Error(), "apislice-namespace-fencing") {
			t.Fatalf("expected apislice-namespace-fencing to deny creating %s, got: %v", badName, err)
		}
	}
	spoofNS := probeNS.DeepCopy()
	spoofNS.Name = "as-pr-b-rt-spoof"
	if _, err := impClient.CoreV1().Namespaces().Create(ctx, spoofNS, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil ||
		(!strings.Contains(err.Error(), "apislice-namespace-fencing") && !strings.Contains(err.Error(), "apislice-routing-label-guard")) {
		t.Fatalf("expected VAP denial when spoofing preview-id on as-pr-b-rt-spoof, got: %v", err)
	}

	for _, protected := range []string{"app-system", mainAlpha, prBSys, prASys, prAAlpha} {
		err := impClient.CoreV1().Namespaces().Delete(ctx, protected, metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
		if err == nil {
			t.Fatalf("expected apislice-namespace-fencing to deny deleting %s", protected)
		}
	}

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
	// Verify subresource fencing (*/*): slice controller SA must NOT mutate main CR /status or /finalizers in team-alpha.
	impDyn, err := kube.NewClientsFromConfig(impCfg)
	if err != nil {
		t.Fatalf("impersonation dynamic client: %v", err)
	}
	subGVR := schema.GroupVersionResource{Group: baseGroup, Version: apiVersion, Resource: pluralName}
	mainCRList, listErr := clients.Dynamic.Resource(subGVR).Namespace(mainAlpha).List(ctx, metav1.ListOptions{})
	if listErr == nil && len(mainCRList.Items) > 0 {
		targetName := mainCRList.Items[0].GetName()
		_, statusErr := impDyn.Dynamic.Resource(subGVR).Namespace(mainAlpha).Patch(ctx, targetName, types.MergePatchType,
			[]byte(`{"status":{"phase":"Hijacked"}}`), metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}}, "status")
		if statusErr == nil || !strings.Contains(statusErr.Error(), "apislice-workload-fencing") {
			t.Fatalf("expected apislice-workload-fencing to deny /status patch on main CR %s/%s, got: %v", mainAlpha, targetName, statusErr)
		}
		_, finErr := impDyn.Dynamic.Resource(subGVR).Namespace(mainAlpha).Patch(ctx, targetName, types.MergePatchType,
			[]byte(`{"metadata":{"finalizers":["evil.example.io/block"]}}`), metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}})
		if finErr == nil || !strings.Contains(finErr.Error(), "apislice-workload-fencing") {
			t.Fatalf("expected apislice-workload-fencing to deny metadata.finalizers patch on main CR %s/%s, got: %v", mainAlpha, targetName, finErr)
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

func verifyPlatformGCGuardVAP(t *testing.T, ctx context.Context, clients *kube.Clients, mainWorkloadCRD, mainWebhookName string) {
	t.Helper()
	// Ensure apislice-platform SA/RBAC exists before impersonation test.
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	kubeconfig := os.Getenv("APISLICE_KUBECONFIG")
	kubeContext := os.Getenv("APISLICE_CONTEXT")
	runCmd(t, repoRoot, "kubectl", "--kubeconfig", kubeconfig, "--context", kubeContext, "apply", "-k", "deploy/platform")

	impCfg := rest.CopyConfig(clients.Config)
	impCfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:apislice-system:apislice-platform"}
	impClients, err := kube.NewClientsFromConfig(impCfg)
	if err != nil {
		t.Fatalf("impersonation clients: %v", err)
	}

	for _, ns := range []string{mainAlpha, "app-system"} {
		err := impClients.Kube.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
		if err == nil || !strings.Contains(err.Error(), "apislice-platform-gc-guard") {
			t.Fatalf("expected apislice-platform-gc-guard to deny deleting namespace %s, got: %v", ns, err)
		}
	}
	err = impClients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Delete(ctx, mainWorkloadCRD, metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
	if err == nil || !strings.Contains(err.Error(), "apislice-platform-gc-guard") {
		t.Fatalf("expected apislice-platform-gc-guard to deny deleting main CRD %s, got: %v", mainWorkloadCRD, err)
	}
	// Verify expanded gc-guard covers ConfigMaps and ValidatingAdmissionPolicies.
	cmName := "gc-guard-probe-cm"
	if _, cmErr := clients.Kube.CoreV1().ConfigMaps(mainAlpha).Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: cmName, Namespace: mainAlpha},
	}, metav1.CreateOptions{}); cmErr == nil {
		t.Cleanup(func() {
			_ = clients.Kube.CoreV1().ConfigMaps(mainAlpha).Delete(context.Background(), cmName, metav1.DeleteOptions{})
		})
		err = impClients.Kube.CoreV1().ConfigMaps(mainAlpha).Delete(ctx, cmName, metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
		if err == nil || !strings.Contains(err.Error(), "apislice-platform-gc-guard") {
			t.Fatalf("expected apislice-platform-gc-guard to deny deleting unlabeled ConfigMap %s/%s, got: %v", mainAlpha, cmName, err)
		}
	}
	// Verify expanded gc-guard covers ConfigMaps, Deployments, and ValidatingWebhookConfigurations.
	// (Note: Kubernetes intentionally exempts ValidatingAdmissionPolicies from VAP self-evaluation.)
	err = impClients.Kube.AppsV1().Deployments("app-system").Delete(ctx, config.OperatorDeploymentName, metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
	if err == nil || !strings.Contains(err.Error(), "apislice-platform-gc-guard") {
		t.Fatalf("expected apislice-platform-gc-guard to deny deleting main Deployment app-system/%s, got: %v", config.OperatorDeploymentName, err)
	}
	err = impClients.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Delete(ctx, mainWebhookName, metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}})
	if err == nil || !strings.Contains(err.Error(), "apislice-platform-gc-guard") {
		t.Fatalf("expected apislice-platform-gc-guard to deny deleting main ValidatingWebhookConfiguration %s, got: %v", mainWebhookName, err)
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
	defer func() { _ = os.Remove(filepath.Join(repoRoot, "staging-policy-controller")) }()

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

func createCR(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name string, spec map[string]any, annotations, labels map[string]string) {
	t.Helper()
	createCRVer(t, ctx, clients, group, apiVersion, ns, name, spec, annotations, labels)
}

func createCRVer(t *testing.T, ctx context.Context, clients *kube.Clients, group, ver, ns, name string, spec map[string]any, annotations, labels map[string]string) {
	t.Helper()
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/" + ver,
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
	if labels != nil {
		obj.SetLabels(labels)
	}
	gvr := schema.GroupVersionResource{Group: group, Version: ver, Resource: pluralName}
	if _, err := clients.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create CR %s/%s %s/%s: %v", group, ver, ns, name, err)
	}
}

func createRouteCR(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name string, spec map[string]any, labels map[string]string) {
	t.Helper()
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/" + apiVersion,
			"kind":       routeKind,
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
			},
			"spec": spec,
		},
	}
	if labels != nil {
		obj.SetLabels(labels)
	}
	gvr := schema.GroupVersionResource{Group: group, Version: apiVersion, Resource: routePlural}
	if _, err := clients.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create AppRoute %s %s/%s: %v", group, ns, name, err)
	}
}

func dryRunCreateCR(ctx context.Context, clients *kube.Clients, group, ns, name string, spec map[string]any, labels map[string]string) error {
	return dryRunCreateCRVer(ctx, clients, group, apiVersion, ns, name, spec, labels)
}

func dryRunCreateCRVer(ctx context.Context, clients *kube.Clients, group, ver, ns, name string, spec map[string]any, labels map[string]string) error {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/" + ver,
			"kind":       kindName,
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
			},
			"spec": spec,
		},
	}
	if labels != nil {
		obj.SetLabels(labels)
	}
	gvr := schema.GroupVersionResource{Group: group, Version: ver, Resource: pluralName}
	_, err := clients.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{
		DryRun: []string{metav1.DryRunAll},
	})
	return err
}

func dryRunCreateRouteCR(ctx context.Context, clients *kube.Clients, group, ns, name string, spec map[string]any, labels map[string]string) error {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/" + apiVersion,
			"kind":       routeKind,
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
			},
			"spec": spec,
		},
	}
	if labels != nil {
		obj.SetLabels(labels)
	}
	gvr := schema.GroupVersionResource{Group: group, Version: apiVersion, Resource: routePlural}
	_, err := clients.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{
		DryRun: []string{metav1.DryRunAll},
	})
	return err
}

func waitCRStatus(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name, wantPhase, wantHandler, wantGroup, wantRuntimeNS string, timeout time.Duration) string {
	t.Helper()
	return waitCRStatusVer(t, ctx, clients, group, apiVersion, ns, name, wantPhase, wantHandler, wantGroup, wantRuntimeNS, timeout)
}

func waitCRStatusVer(t *testing.T, ctx context.Context, clients *kube.Clients, group, ver, ns, name, wantPhase, wantHandler, wantGroup, wantRuntimeNS string, timeout time.Duration) string {
	t.Helper()
	gvr := schema.GroupVersionResource{Group: group, Version: ver, Resource: pluralName}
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
			t.Fatalf("timed out waiting for CR %s/%s (%s/%s): want phase=%q handler=%q group=%q runtimeNS=%q; last=%s",
				ns, name, group, ver, wantPhase, wantHandler, wantGroup, wantRuntimeNS, last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func waitRouteStatus(t *testing.T, ctx context.Context, clients *kube.Clients, group, ns, name, wantHandler, wantGroup, wantMode string, timeout time.Duration) {
	t.Helper()
	gvr := schema.GroupVersionResource{Group: group, Version: apiVersion, Resource: routePlural}
	deadline := time.Now().Add(timeout)
	var last string
	for {
		obj, err := clients.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
			handler, _, _ := unstructured.NestedString(obj.Object, "status", "handledBy")
			apiGrp, _, _ := unstructured.NestedString(obj.Object, "status", "apiGroup")
			mode, _, _ := unstructured.NestedString(obj.Object, "status", "shardMode")
			last = fmt.Sprintf("phase=%q handler=%q group=%q mode=%q", phase, handler, apiGrp, mode)
			if phase == "Ready" && handler == wantHandler && apiGrp == wantGroup && mode == wantMode {
				return
			}
		} else {
			last = err.Error()
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for AppRoute %s/%s (%s): want handler=%q group=%q mode=%q; last=%s",
				ns, name, group, wantHandler, wantGroup, wantMode, last)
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

func waitNotFound(t *testing.T, label string, timeout time.Duration, fn func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := fn()
		if apierrors.IsNotFound(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s to be NotFound, last err: %v", label, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "cp", "-R", src, dst)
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
	cmd := exec.CommandContext(t.Context(), name, args...)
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
