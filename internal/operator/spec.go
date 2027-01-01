package operator

import (
	"encoding/json"
	"fmt"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
)

func findUnapprovedExtraResources(requested, approved []config.AllowedResourceRule) []string {
	if len(requested) == 0 {
		return nil
	}
	const (
		levelNone      = 0
		levelReadOnly  = 1
		levelReadWrite = 2
	)
	allowMap := map[string]map[string]int{}
	for _, rule := range approved {
		if allowMap[rule.APIGroup] == nil {
			allowMap[rule.APIGroup] = map[string]int{}
		}
		level := levelReadWrite
		if rule.ReadOnly {
			level = levelReadOnly
		}
		for _, res := range rule.Resources {
			if level > allowMap[rule.APIGroup][res] {
				allowMap[rule.APIGroup][res] = level
			}
		}
	}
	var rejected []string
	for _, rule := range requested {
		reqLevel := levelReadWrite
		if rule.ReadOnly {
			reqLevel = levelReadOnly
		}
		for _, res := range rule.Resources {
			gotLevel := levelNone
			if allowMap[rule.APIGroup] != nil {
				gotLevel = allowMap[rule.APIGroup][res]
			}
			if gotLevel < reqLevel {
				if gotLevel == levelReadOnly && reqLevel == levelReadWrite {
					rejected = append(rejected, rule.APIGroup+"/"+res+" (read-only approved)")
				} else {
					rejected = append(rejected, rule.APIGroup+"/"+res)
				}
			}
		}
	}
	return rejected
}

func buildTargetConfig(ps *platformv1alpha1.PreviewSlice) (*config.TargetConfig, error) {
	crds := make([]config.CRDConfig, 0, len(ps.Spec.CRDs))
	for i, c := range ps.Spec.CRDs {
		var probe map[string]any
		if c.ProbeSpecJSON != "" {
			if err := json.Unmarshal([]byte(c.ProbeSpecJSON), &probe); err != nil {
				return nil, fmt.Errorf("invalid spec.crds[%d].probeSpecJSON: %w", i, err)
			}
		}
		var verProbes map[string]map[string]any
		if len(c.VersionProbeSpecsJSON) > 0 {
			verProbes = map[string]map[string]any{}
			for ver, raw := range c.VersionProbeSpecsJSON {
				var m map[string]any
				if err := json.Unmarshal([]byte(raw), &m); err != nil {
					return nil, fmt.Errorf("invalid spec.crds[%d].versionProbeSpecsJSON[%q]: %w", i, ver, err)
				}
				verProbes[ver] = m
			}
		}
		crds = append(crds, config.CRDConfig{
			Group:             c.Group,
			Kind:              c.Kind,
			Plural:            c.Plural,
			Versions:          append([]string(nil), c.Versions...),
			StorageVersion:    c.StorageVersion,
			Conversion:        c.ConversionEnabled,
			ProbeSpec:         probe,
			VersionProbeSpecs: verProbes,
		})
	}
	var op *config.OperatorConfig
	if ps.Spec.Operator != nil {
		var extraNS, extraPod map[string]string
		if len(ps.Spec.Operator.ExtraNamespaceLabels) > 0 {
			extraNS = make(map[string]string, len(ps.Spec.Operator.ExtraNamespaceLabels))
			for k, v := range ps.Spec.Operator.ExtraNamespaceLabels {
				extraNS[k] = v
			}
		}
		if len(ps.Spec.Operator.ExtraPodLabels) > 0 {
			extraPod = make(map[string]string, len(ps.Spec.Operator.ExtraPodLabels))
			for k, v := range ps.Spec.Operator.ExtraPodLabels {
				extraPod[k] = v
			}
		}
		op = &config.OperatorConfig{
			ServiceAccountName:   ps.Spec.Operator.ServiceAccountName,
			DeploymentName:       ps.Spec.Operator.DeploymentName,
			WebhookServiceName:   ps.Spec.Operator.WebhookServiceName,
			WebhookTLSSecretName: ps.Spec.Operator.WebhookTLSSecretName,
			Args:                 append([]string(nil), ps.Spec.Operator.Args...),
			WebhookCertDir:       ps.Spec.Operator.WebhookCertDir,
			WebhookPort:          ps.Spec.Operator.WebhookPort,
			HealthPort:           ps.Spec.Operator.HealthPort,
			ExtraNamespaceLabels: extraNS,
			ExtraPodLabels:       extraPod,
		}
		if err := config.ValidateOperatorConfig(op); err != nil {
			return nil, fmt.Errorf("invalid spec.operator: %w", err)
		}
	}
	var extra []config.AllowedResourceRule
	for _, e := range ps.Spec.ExtraAllowedResources {
		extra = append(extra, config.AllowedResourceRule{
			APIGroup:  e.APIGroup,
			Resources: append([]string(nil), e.Resources...),
			ReadOnly:  e.ReadOnly,
		})
	}
	target := &config.TargetConfig{
		Name:                  ps.Spec.PreviewID,
		BaseGroup:             ps.Spec.BaseGroup,
		CRDs:                  crds,
		Operator:              op,
		ExtraAllowedResources: extra,
	}
	if ps.Spec.APIProxy != nil {
		target.APIProxy = &config.APIProxyConfig{
			Enabled:           ps.Spec.APIProxy.Enabled,
			Image:             ps.Spec.APIProxy.Image,
			Port:              ps.Spec.APIProxy.Port,
			RewriteNamespaces: ps.Spec.APIProxy.RewriteNamespaces,
		}
	}
	if err := target.ValidateCore(); err != nil {
		return nil, err
	}
	return target, nil
}
