package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/manifest"
)

func cmdTransformCR(args []string) error {
	fs := flag.NewFlagSet("transform-cr", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID (DNS-1123 label, 1..20 chars)")
	modeFlag := fs.String("mode", "", "Slice mode: group or shard (defaults to apislice.yaml defaultMode, or group)")
	source := fs.String("source", "", "Optional directory containing apislice.yaml")
	groupFlag := fs.String("group", "", "Optional comma-separated base API group(s) (required if --source is omitted)")
	input := fs.String("input", "", "Input YAML manifest path (use - for stdin)")
	output := fs.String("output", "", "Output YAML manifest path (defaults to stdout)")
	prefixNS := fs.Bool("prefix-namespaces", false, "Prefix namespaces with as-<id>- (skipping protected system namespaces)")
	nsMapFlag := fs.String("namespace-map", "", "Optional comma-separated namespace mappings (src=dst,...)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	if strings.TrimSpace(*input) == "" {
		return fmt.Errorf("--input is required (use - for stdin)")
	}
	if strings.TrimSpace(*source) == "" && strings.TrimSpace(*groupFlag) == "" {
		return fmt.Errorf("at least one of --source or --group is required")
	}

	var target *config.TargetConfig
	if strings.TrimSpace(*source) != "" {
		var err error
		target, err = config.LoadTargetConfig(*source)
		if err != nil {
			return err
		}
	}

	mode := config.ModeGroup
	if strings.TrimSpace(*modeFlag) != "" {
		parsed, err := config.ParseSliceMode(*modeFlag)
		if err != nil {
			return err
		}
		if parsed == config.ModeAuto {
			mode = config.ModeGroup
		} else {
			mode = parsed
		}
	} else if target != nil {
		if def := target.EffectiveDefaultMode(); def == config.ModeShard {
			mode = config.ModeShard
		}
	}

	var baseGroups []string
	if target != nil {
		baseGroups = append(baseGroups, target.AllBaseGroups()...)
	}
	if strings.TrimSpace(*groupFlag) != "" {
		for _, part := range strings.Split(*groupFlag, ",") {
			if g := strings.TrimSpace(part); g != "" {
				baseGroups = append(baseGroups, g)
			}
		}
	}
	gm := config.NewGroupMap(*id, mode, baseGroups)
	if gm.Len() == 0 {
		return fmt.Errorf("no valid API groups resolved from --source/--group")
	}

	nsMap, err := parseNamespaceMap(*nsMapFlag)
	if err != nil {
		return err
	}

	var raw []byte
	if *input == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(*input)
	}
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}

	out, err := manifest.TransformCRYAML(raw, manifest.TransformCROptions{
		PreviewID:        *id,
		Mode:             mode,
		GroupMap:         gm,
		PrefixNamespaces: *prefixNS,
		NamespaceMap:     nsMap,
	})
	if err != nil {
		return err
	}

	if strings.TrimSpace(*output) == "" || *output == "-" {
		fmt.Print(string(out))
		return nil
	}
	return os.WriteFile(*output, out, 0o600)
}

func parseNamespaceMap(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, entry := range strings.Split(trimmed, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return nil, fmt.Errorf("invalid --namespace-map entry %q (expected src=dst)", entry)
		}
		out[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
	}
	return out, nil
}
