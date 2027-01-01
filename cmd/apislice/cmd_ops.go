package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/doctor"
	"github.com/sh05/kube-apislice/internal/initcfg"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/report"
	"github.com/sh05/kube-apislice/internal/state"
	"github.com/sh05/kube-apislice/internal/version"
)

func statusFromPreviewSlice(ps *platformv1alpha1.PreviewSlice) report.StatusReport {
	mode := config.ModeGroup
	if ps.Spec.Mode == string(config.ModeShard) {
		mode = config.ModeShard
	}
	targetGroup := ps.Status.TargetGroup
	if targetGroup == "" {
		targetGroup = ps.Spec.TargetGroup
	}
	crds := make([]state.CRDRecord, 0, len(ps.Spec.CRDs))
	for _, c := range ps.Spec.CRDs {
		bg := c.Group
		if bg == "" {
			bg = ps.Spec.BaseGroup
		}
		tg := targetGroup
		if mode == config.ModeShard {
			tg = bg
		} else if bg != ps.Spec.BaseGroup {
			tg = config.TargetGroup(ps.Spec.PreviewID, bg)
		}
		crds = append(crds, state.CRDRecord{
			Name:              config.PreviewCRDName(c.Plural, tg),
			Group:             bg,
			TargetGroup:       tg,
			Kind:              c.Kind,
			Plural:            c.Plural,
			Versions:          append([]string(nil), c.Versions...),
			StorageVersion:    c.StorageVersion,
			ConversionEnabled: c.ConversionEnabled,
		})
	}
	var certExp time.Time
	if ps.Status.CertExpiresAt != nil {
		certExp = ps.Status.CertExpiresAt.Time
	}
	var certIssuer *config.CertIssuerRef
	if ps.Spec.CertIssuerRef != nil {
		norm := (&config.CertIssuerRef{
			Name:  ps.Spec.CertIssuerRef.Name,
			Kind:  ps.Spec.CertIssuerRef.Kind,
			Group: ps.Spec.CertIssuerRef.Group,
		}).Normalized()
		certIssuer = &norm
	}
	var apiProxyRec *config.APIProxyConfig
	if ps.Spec.APIProxy != nil && ps.Spec.APIProxy.Enabled && (mode == config.ModeShard || ps.Spec.APIProxy.RewriteNamespaces) {
		port := ps.Spec.APIProxy.Port
		if port <= 0 {
			port = config.DefaultProxyPort
		}
		apiProxyRec = &config.APIProxyConfig{
			Enabled:           true,
			Image:             ps.Spec.APIProxy.Image,
			Port:              port,
			RewriteNamespaces: ps.Spec.APIProxy.RewriteNamespaces,
		}
	}
	var stall *state.StallDiagnostics
	if ps.Status.StallReason != "" {
		stall = &state.StallDiagnostics{
			StalledPhase:               state.PhaseWaitingCRDeletion,
			Reason:                     ps.Status.StallReason,
			RemainingManagedNamespaces: append([]string(nil), ps.Status.ManagedRuntimeNamespaces...),
		}
	}
	rec := &state.PreviewRecord{
		PreviewID:         ps.Spec.PreviewID,
		Mode:              mode,
		ModeReason:        "loaded from PreviewSlice CR",
		ApplySetID:        ps.Status.ApplySetID,
		BaseGroup:         ps.Spec.BaseGroup,
		TargetGroup:       targetGroup,
		SystemNamespace:   ps.Status.SystemNamespace,
		TenantNamespaces:  append([]string(nil), ps.Status.TenantNamespaces...),
		Image:             ps.Spec.Image,
		Phase:             state.Phase(ps.Status.Phase),
		TTL:               ps.Spec.TTL,
		CertExpiresAt:     certExp,
		CertIssuerRef:     certIssuer,
		APIProxy:          apiProxyRec,
		CRDs:              crds,
		VerificationScope: state.NewVerificationScope(mode, ps.Spec.BaseGroup, targetGroup, crds),
		StallDiagnostics:  stall,
	}
	return report.StatusReport{
		Record:                   rec,
		LiveCRCount:              ps.Status.LiveCRCount,
		ManagedRuntimeNamespaces: append([]string(nil), ps.Status.ManagedRuntimeNamespaces...),
	}
}

func loadStatusFromPreviewSlice(ctx context.Context, clients *kube.Clients, previewID string) (report.StatusReport, error) {
	psGVR := schema.GroupVersionResource{
		Group:    platformv1alpha1.GroupVersion.Group,
		Version:  platformv1alpha1.GroupVersion.Version,
		Resource: "previewslices",
	}
	obj, err := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, previewID, metav1.GetOptions{})
	if err != nil {
		return report.StatusReport{}, err
	}
	var ps platformv1alpha1.PreviewSlice
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ps); err != nil {
		return report.StatusReport{}, fmt.Errorf("convert PreviewSlice %s/%s: %w", config.PlatformNamespace, previewID, err)
	}
	return statusFromPreviewSlice(&ps), nil
}

func cmdStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit status as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit status as Markdown with sticky marker")
	showEvents := fs.Bool("events", false, "Include recent events.k8s.io/v1 Events for this slice from the platform namespace")
	fromPreviewSlice := fs.Bool("from-previewslice", false, "Read status strictly from the PreviewSlice CR (no cluster-scoped RBAC required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}

	var out report.StatusReport
	if *fromPreviewSlice {
		out, err = loadStatusFromPreviewSlice(ctx, clients, *id)
		if err != nil {
			return err
		}
		if *showEvents {
			if evs, evErr := kube.RecentSliceEvents(ctx, clients, *id, 10); evErr == nil {
				out.RecentEvents = evs
			} else if apierrors.IsForbidden(evErr) {
				fmt.Fprintf(os.Stderr, "warning: forbidden reading events in %s; omitting events\n", config.PlatformNamespace)
			} else {
				return evErr
			}
		}
	} else {
		rec, loadErr := state.Load(ctx, clients.Kube, *id)
		if loadErr != nil {
			if apierrors.IsForbidden(loadErr) {
				out, err = loadStatusFromPreviewSlice(ctx, clients, *id)
				if err != nil {
					return loadErr
				}
				if *showEvents {
					if evs, evErr := kube.RecentSliceEvents(ctx, clients, *id, 10); evErr == nil {
						out.RecentEvents = evs
					} else if apierrors.IsForbidden(evErr) {
						fmt.Fprintf(os.Stderr, "warning: forbidden reading events in %s; omitting events\n", config.PlatformNamespace)
					} else {
						return evErr
					}
				}
			} else {
				return loadErr
			}
		} else {
			listOpts := metav1.ListOptions{}
			if rec.EffectiveMode() == config.ModeShard {
				listOpts.LabelSelector = config.LabelPreviewID + "=" + rec.PreviewID
			}
			crCount := 0
			crForbidden := false
			countsByCRD := map[string]int{}
			for _, crdRec := range rec.EffectiveCRDs() {
				gvr := schema.GroupVersionResource{Group: crdRec.EffectiveTargetGroup(rec.TargetGroup), Version: crdRec.StorageVersion, Resource: crdRec.Plural}
				if list, err := clients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, listOpts); err == nil {
					countsByCRD[crdRec.Plural] = len(list.Items)
					crCount += len(list.Items)
				} else if apierrors.IsForbidden(err) {
					crForbidden = true
					fmt.Fprintf(os.Stderr, "warning: forbidden listing %s; omitting count\n", crdRec.Plural)
				} else if !apierrors.IsNotFound(err) {
					return err
				}
			}

			var runtimeNSs []string
			nsForbidden := false
			if nsList, nsErr := kube.ManagedRuntimeNamespaces(ctx, clients, *id); nsErr == nil {
				runtimeNSs = nsList
			} else if apierrors.IsForbidden(nsErr) {
				nsForbidden = true
				fmt.Fprintf(os.Stderr, "warning: forbidden listing managed runtime namespaces; omitting\n")
			} else {
				return nsErr
			}
			if crForbidden || nsForbidden {
				if psOut, psErr := loadStatusFromPreviewSlice(ctx, clients, *id); psErr == nil {
					if crForbidden {
						crCount = psOut.LiveCRCount
					}
					if nsForbidden {
						runtimeNSs = psOut.ManagedRuntimeNamespaces
					}
					if rec.StallDiagnostics == nil && psOut.Record != nil {
						rec.StallDiagnostics = psOut.Record.StallDiagnostics
					}
				}
			}

			depLabel := rec.OwnedResources.Deployment
			if depLabel == "" {
				depLabel = config.OperatorDeploymentName
			}
			var podInfos []state.PodHealthInfo
			if pods, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).List(ctx, metav1.ListOptions{
				LabelSelector: "app.kubernetes.io/name=" + depLabel,
			}); err == nil {
				for _, p := range pods.Items {
					ready := false
					for _, c := range p.Status.Conditions {
						if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
							ready = true
						}
					}
					podInfos = append(podInfos, state.PodHealthInfo{
						Namespace: p.Namespace,
						Name:      p.Name,
						Phase:     string(p.Status.Phase),
						Ready:     ready,
					})
				}
			}

			var recentEvents []state.SliceEventInfo
			if *showEvents {
				if evs, evErr := kube.RecentSliceEvents(ctx, clients, *id, 10); evErr == nil {
					recentEvents = evs
				} else if apierrors.IsForbidden(evErr) {
					fmt.Fprintf(os.Stderr, "warning: forbidden reading events in %s; omitting events\n", config.PlatformNamespace)
				} else {
					return evErr
				}
			}

			out = report.StatusReport{
				Record:                   rec,
				LiveCRCount:              crCount,
				LiveCRCountsByCRD:        countsByCRD,
				ManagedRuntimeNamespaces: runtimeNSs,
				ControllerPods:           podInfos,
				RecentEvents:             recentEvents,
			}
		}
	}

	rec := out.Record
	crCount := out.LiveCRCount
	countsByCRD := out.LiveCRCountsByCRD
	runtimeNSs := out.ManagedRuntimeNamespaces
	recentEvents := out.RecentEvents
	if *jsonOut {
		return printJSON(out)
	}
	if *markdownOut {
		fmt.Print(report.FormatStatusMarkdown(out))
		return nil
	}
	tlsMode := "self-signed"
	if rec.CertIssuerRef != nil {
		tlsMode = fmt.Sprintf("cert-manager (%s)", rec.CertIssuerRef.String())
	}
	proxyState := "disabled"
	if rec.APIProxy != nil && rec.APIProxy.Enabled {
		proxyState = fmt.Sprintf("enabled (image=%s port=%d rewriteNS=%v)", rec.APIProxy.Image, rec.APIProxy.Port, rec.APIProxy.RewriteNamespaces)
	}
	fmt.Printf("apislice: %s\nmode: %s\napplySetID: %s\nphase: %s\ngroup: %s\nsystemNS: %s\ntenantNS: %v\nmanagedRuntimeNS: %v\nimage: %s\ntlsMode: %s\napiProxy: %s\nliveCRs: %d (%v)\n",
		rec.PreviewID, rec.EffectiveMode(), rec.ApplySetID, rec.Phase, rec.TargetGroup, rec.SystemNamespace, rec.TenantNamespaces, runtimeNSs, rec.Image, tlsMode, proxyState, crCount, countsByCRD)
	printScope(rec.VerificationScope)
	if rec.StallDiagnostics != nil {
		fmt.Printf("stallDiagnostics: phase=%s reason=%s remainingCRs=%d remainingRuntimeNS=%v\n",
			rec.StallDiagnostics.StalledPhase, rec.StallDiagnostics.Reason, len(rec.StallDiagnostics.RemainingCRs), rec.StallDiagnostics.RemainingManagedNamespaces)
	}
	if len(recentEvents) > 0 {
		fmt.Println("recentEvents:")
		for _, ev := range recentEvents {
			fmt.Printf("  - %s %s/%s: %s\n", ev.Timestamp.Format(time.RFC3339), ev.Type, ev.Reason, ev.Note)
		}
	}
	return nil
}

func cmdList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit slice list as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit slice list as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	recs, err := state.List(ctx, clients.Kube)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	items := make([]report.SliceSummaryItem, 0, len(recs))
	for _, rec := range recs {
		ref := rec.UpdatedAt
		if ref.IsZero() {
			ref = rec.CreatedAt
		}
		age := now.Sub(ref)
		if age < 0 {
			age = 0
		}
		certExp := ""
		if !rec.CertExpiresAt.IsZero() {
			certExp = rec.CertExpiresAt.UTC().Format(time.RFC3339)
		}
		certIssuer := ""
		if rec.CertIssuerRef != nil {
			certIssuer = rec.CertIssuerRef.String()
		}
		items = append(items, report.SliceSummaryItem{
			PreviewID:     rec.PreviewID,
			Mode:          string(rec.EffectiveMode()),
			Phase:         rec.Phase,
			Age:           age.Truncate(time.Second).String(),
			TTL:           rec.TTL,
			CertExpiresAt: certExp,
			CertIssuer:    certIssuer,
			TargetGroup:   rec.TargetGroup,
			SystemNS:      rec.SystemNamespace,
		})
	}
	if *jsonOut {
		return printJSON(items)
	}
	if *markdownOut {
		fmt.Print(report.FormatListMarkdown(items))
		return nil
	}
	if len(items) == 0 {
		fmt.Println("no managed slices found")
		return nil
	}
	for _, it := range items {
		fmt.Printf("%s\tmode=%s\tphase=%s\tage=%s\tttl=%s\tgroup=%s\tsystemNS=%s\n",
			it.PreviewID, it.Mode, it.Phase, it.Age, it.TTL, it.TargetGroup, it.SystemNS)
	}
	return nil
}

func cmdGC(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	ttl := fs.Duration("ttl", 24*time.Hour, "Default TTL before reclaiming inactive slices")
	stalledTTL := fs.Duration("stalled-ttl", 0, "Minimum age before retrying DeleteStalled slices (0 retries immediately)")
	includeStalled := fs.Bool("include-stalled", true, "Retry teardown for DeleteStalled slices")
	dryRun := fs.Bool("dry-run", false, "Report candidates without deleting resources")
	timeout := fs.Duration("timeout", 90*time.Second, "Per-slice delete timeout")
	failOnStalled := fs.Bool("fail-on-stalled", false, "Exit non-zero if any slice remains DeleteStalled")
	metricsFile := fs.String("metrics-file", "", "Optional path to write Prometheus exposition metrics atomically")
	webhookURL := fs.String("webhook-url", "", "Optional HTTP webhook URL alerted when GC observes stalled or failed slices")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit GC report as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit GC report as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	rep, err := kube.RunGC(ctx, clients, kube.GCOptions{
		TTL:                  *ttl,
		StalledTTL:           *stalledTTL,
		IncludeDeleteStalled: *includeStalled,
		DryRun:               *dryRun,
		DeleteTimeout:        *timeout,
		MetricsFile:          *metricsFile,
		WebhookURL:           *webhookURL,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		if err := printJSON(rep); err != nil {
			return err
		}
	} else if *markdownOut {
		fmt.Print(report.FormatGCMarkdown(rep))
	} else {
		fmt.Printf("apislice gc (dryRun=%v ttl=%s): total=%d candidates=%d deleted=%d delegated=%d stalled=%d failed=%d skipped=%d\n",
			rep.DryRun, rep.DefaultTTL, rep.Total, rep.Candidates, rep.DeletedCount, rep.DelegatedCount, rep.StalledCount, rep.FailedCount, rep.SkippedCount)
		for _, it := range rep.Items {
			fmt.Printf("  - %s (mode=%s phase=%s age=%s ttl=%s): %s (%s)\n",
				it.PreviewID, it.Mode, it.Phase, it.Age, it.EffectiveTTL, it.Action, it.Reason)
		}
	}
	if rep.FailedCount > 0 {
		return fmt.Errorf("gc encountered %d failed slice deletion(s)", rep.FailedCount)
	}
	if *failOnStalled && rep.StalledCount > 0 {
		return fmt.Errorf("gc encountered %d DeleteStalled slice(s)", rep.StalledCount)
	}
	return nil
}

func cmdExtend(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("extend", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	ttl := fs.Duration("ttl", 0, "New TTL duration measured from now (e.g. 12h, 48h)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit extend result as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	if *ttl <= 0 {
		return fmt.Errorf("--ttl must be a positive duration (e.g. 12h)")
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	res, err := kube.ExtendTTL(ctx, clients, kube.ExtendOptions{
		PreviewID: *id,
		TTL:       *ttl,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Printf("extended apislice %s ttl=%s (previous=%q expiresAt=%s previewSliceSynced=%v)\n",
		res.PreviewID, res.TTL, res.PreviousTTL, res.ExpiresAt.Format(time.RFC3339), res.UpdatedPreviewSlice)
	return nil
}

func cmdLogs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	container := fs.String("container", "manager", "Container name to stream logs from (manager, apislice-apiproxy, or all)")
	tail := fs.Int64("tail", 100, "Number of recent log lines to show (0 for all)")
	since := fs.Duration("since", 0, "Only return logs newer than a relative duration (e.g. 5m)")
	previous := fs.Bool("previous", false, "Print logs for the previous terminated container")
	follow := fs.Bool("follow", false, "Stream logs continuously")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	if *tail < 0 {
		return fmt.Errorf("--tail must be >= 0 (got %d)", *tail)
	}
	if *since < 0 {
		return fmt.Errorf("--since must be >= 0 (got %s)", *since)
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	return kube.StreamControllerLogs(ctx, clients, kube.LogsOptions{
		PreviewID: *id,
		Container: *container,
		TailLines: *tail,
		Since:     *since,
		Previous:  *previous,
		Follow:    *follow,
	}, os.Stdout)
}

func cmdDoctor(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	source := fs.String("source", ".", "Source operator directory containing apislice.yaml")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	controllerGen := fs.String("controller-gen", "", "Path to controller-gen binary")
	certIssuerFlag := fs.String("cert-issuer", "", "Optional cert-manager ClusterIssuer to verify (e.g. ClusterIssuer/my-ca or my-ca)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path (omit to run offline checks only)")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit doctor report as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit doctor report as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	certIssuer, err := config.ParseCertIssuerFlag(*certIssuerFlag)
	if err != nil {
		return err
	}
	effectivePlatformNS := config.ResolvePlatformNamespace(*platformNS)
	defer withPlatformNamespace(effectivePlatformNS)()

	var clients *kube.Clients
	if strings.TrimSpace(*kubeconfig) != "" {
		var err error
		clients, err = kube.NewClients(*kubeconfig, *kubeContext)
		if err != nil {
			return err
		}
	}
	rep := doctor.Run(ctx, doctor.Options{
		SourceDir:         *source,
		ControllerGenPath: *controllerGen,
		PlatformNamespace: effectivePlatformNS,
		CertIssuer:        certIssuer,
		Clients:           clients,
	})
	if *jsonOut {
		if err := printJSON(rep); err != nil {
			return err
		}
	} else if *markdownOut {
		fmt.Print(doctor.FormatMarkdown(rep))
	} else {
		fmt.Print(doctor.FormatText(rep))
	}
	if !rep.OK {
		return fmt.Errorf("doctor reported one or more failed checks")
	}
	return nil
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	source := fs.String("source", ".", "Operator repository directory to inspect")
	out := fs.String("out", "", "Output path for apislice.yaml (defaults to <source>/apislice.yaml; use - for stdout)")
	name := fs.String("name", "", "Optional logical operator name (defaults to directory basename)")
	force := fs.Bool("force", false, "Overwrite existing output file if present")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, data, err := initcfg.Generate(initcfg.Options{
		SourceDir: *source,
		Name:      *name,
	})
	if err != nil {
		return err
	}

	outPath := strings.TrimSpace(*out)
	if outPath == "-" {
		fmt.Print(string(data))
		return nil
	}
	if outPath == "" {
		outPath = filepath.Join(*source, config.TargetConfigFileName)
	}
	if !*force {
		if _, err := os.Stat(outPath); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite or --out - for stdout)", outPath)
		}
	}
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return err
	}
	if _, statErr := os.Stat(filepath.Join(*source, "config", "webhook", "manifests.yaml")); statErr == nil {
		for _, crd := range cfg.CRDs {
			if len(crd.ProbeSpec) == 0 {
				fmt.Fprintf(os.Stderr, "warning: CRD %s has no probeSpec (add one in %s to enable webhook DryRun readiness probes)\n", crd.Kind, outPath)
			}
		}
	}
	fmt.Printf("wrote %s (name=%s baseGroup=%s crds=%d goRefs=%d)\n",
		outPath, cfg.Name, cfg.BaseGroup, len(cfg.CRDs), len(cfg.GoReferenceFiles))
	return nil
}


func cmdCompletion(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: apislice completion <bash|zsh|fish>")
	}
	script, err := generateCompletion(args[0])
	if err != nil {
		return err
	}
	fmt.Print(script)
	return nil
}

func cmdVersion(args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Emit version info as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(version.Get())
	}
	fmt.Printf("apislice %s\n", version.String())
	return nil
}

