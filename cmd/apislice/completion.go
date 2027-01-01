package main

import (
	"fmt"
	"strings"
)

var allSubcommands = []string{
	"render",
	"diff",
	"apply",
	"wait",
	"status",
	"list",
	"delete",
	"gc",
	"extend",
	"logs",
	"doctor",
	"init",
	"apiproxy",
	"inject-proxy",
	"transform-cr",
	"completion",
	"version",
}

var subcommandFlags = map[string][]string{
	"render":       {"--id", "--out", "--source", "--manifest-source", "--base-source", "--base-ref", "--mode", "--rewrite-strategy", "--platform-namespace", "--ttl", "--cert-ttl", "--cert-issuer", "--enforce-psa-restricted", "--network-policy", "--api-proxy", "--proxy-image", "--proxy-port", "--proxy-rewrite-namespaces", "--image", "--build", "--push", "--kind-cluster", "--dockerfile", "--main-pkg", "--binary-rel", "--platform", "--tenant-namespaces", "--controller-gen", "--emit-cr"},
	"diff":         {"--id", "--source", "--manifest-source", "--base-source", "--base-ref", "--mode", "--rewrite-strategy", "--platform-namespace", "--ttl", "--cert-ttl", "--cert-issuer", "--enforce-psa-restricted", "--network-policy", "--api-proxy", "--proxy-image", "--proxy-port", "--proxy-rewrite-namespaces", "--image", "--tenant-namespaces", "--controller-gen", "--json", "--markdown"},
	"apply":        {"--id", "--source", "--manifest-source", "--base-source", "--base-ref", "--mode", "--rewrite-strategy", "--platform-namespace", "--ttl", "--cert-ttl", "--cert-issuer", "--enforce-psa-restricted", "--network-policy", "--api-proxy", "--proxy-image", "--proxy-port", "--proxy-rewrite-namespaces", "--image", "--tenant-namespaces", "--kind-cluster", "--skip-build", "--push", "--dockerfile", "--main-pkg", "--binary-rel", "--platform", "--controller-gen", "--kubeconfig", "--context", "--work-dir"},
	"wait":         {"--id", "--timeout", "--platform-namespace", "--from-previewslice", "--kubeconfig", "--context", "--json"},
	"status":       {"--id", "--events", "--platform-namespace", "--from-previewslice", "--kubeconfig", "--context", "--json", "--markdown"},
	"list":         {"--platform-namespace", "--kubeconfig", "--context", "--json", "--markdown"},
	"delete":       {"--id", "--timeout", "--platform-namespace", "--keep-record", "--direct", "--kubeconfig", "--context", "--json"},
	"gc":           {"--ttl", "--stalled-ttl", "--include-stalled", "--dry-run", "--timeout", "--fail-on-stalled", "--metrics-file", "--webhook-url", "--platform-namespace", "--kubeconfig", "--context", "--json", "--markdown"},
	"extend":       {"--id", "--ttl", "--platform-namespace", "--kubeconfig", "--context", "--json"},
	"logs":         {"--id", "--container", "--tail", "--since", "--previous", "--follow", "--platform-namespace", "--kubeconfig", "--context"},
	"doctor":       {"--source", "--controller-gen", "--cert-issuer", "--platform-namespace", "--kubeconfig", "--context", "--json", "--markdown"},
	"init":         {"--source", "--out", "--name", "--force"},
	"apiproxy":     {"--listen", "--health-addr", "--mode", "--group", "--preview-id", "--managed-namespace-prefix", "--rewrite-namespaces", "--tls-cert", "--tls-key", "--upstream", "--upstream-ca"},
	"inject-proxy": {"--input", "--output", "--namespace", "--group", "--proxy-image", "--proxy-port", "--cert-ttl"},
	"transform-cr": {"--id", "--mode", "--source", "--group", "--input", "--output", "--prefix-namespaces", "--namespace-map"},
	"version":      {"--json"},
}

func generateCompletion(shell string) (string, error) {
	cmds := strings.Join(allSubcommands, " ")
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "bash":
		var cases strings.Builder
		for _, c := range allSubcommands {
			if flags, ok := subcommandFlags[c]; ok && len(flags) > 0 {
				fmt.Fprintf(&cases, "    %s)\n      COMPREPLY=( $(compgen -W \"%s\" -- \"${cur}\") )\n      return 0\n      ;;\n", c, strings.Join(flags, " "))
			}
		}
		return fmt.Sprintf(`# bash completion for apislice
_apislice_completions() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  local commands="%s"
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "${commands}" -- "${cur}") )
    return 0
  fi
  if [[ "${COMP_WORDS[1]}" == "completion" && ${COMP_CWORD} -eq 2 ]]; then
    COMPREPLY=( $(compgen -W "bash zsh fish" -- "${cur}") )
    return 0
  fi
  if [[ "${COMP_WORDS[COMP_CWORD-1]}" == "--mode" ]]; then
    if [[ "${COMP_WORDS[1]}" == "apiproxy" ]]; then
      COMPREPLY=( $(compgen -W "shard main group" -- "${cur}") )
    else
      COMPREPLY=( $(compgen -W "auto group shard" -- "${cur}") )
    fi
    return 0
  fi
  case "${COMP_WORDS[1]}" in
%s  esac
}
complete -F _apislice_completions apislice
`, cmds, cases.String()), nil

	case "zsh":
		var entries []string
		for _, c := range allSubcommands {
			entries = append(entries, fmt.Sprintf("    '%s'", c))
		}
		var cases strings.Builder
		for _, c := range allSubcommands {
			if flags, ok := subcommandFlags[c]; ok && len(flags) > 0 {
				fmt.Fprintf(&cases, "      %s)\n        compadd %s\n        ;;\n", c, strings.Join(flags, " "))
			}
		}
		return fmt.Sprintf(`#compdef apislice
_apislice() {
  local -a commands
  commands=(
%s
  )
  if (( CURRENT == 2 )); then
    _describe 'command' commands
  elif [[ "${words[2]}" == "completion" && CURRENT == 3 ]]; then
    compadd bash zsh fish
  elif [[ "${words[CURRENT-1]}" == "--mode" ]]; then
    if [[ "${words[2]}" == "apiproxy" ]]; then
      compadd shard main group
    else
      compadd auto group shard
    fi
  else
    case "${words[2]}" in
%s    esac
  fi
}
_apislice "$@"
`, strings.Join(entries, "\n"), cases.String()), nil

	case "fish":
		var lines []string
		lines = append(lines, "# fish completion for apislice")
		for _, c := range allSubcommands {
			lines = append(lines, fmt.Sprintf("complete -c apislice -f -n '__fish_use_subcommand' -a '%s'", c))
			for _, f := range subcommandFlags[c] {
				longName := strings.TrimPrefix(f, "--")
				lines = append(lines, fmt.Sprintf("complete -c apislice -f -n '__fish_seen_subcommand_from %s' -l '%s'", c, longName))
			}
		}
		lines = append(lines, "complete -c apislice -f -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish'")
		lines = append(lines, "complete -c apislice -f -n '__fish_seen_subcommand_from apiproxy; and __fish_prev_arg_in --mode' -a 'shard main group'")
		lines = append(lines, "complete -c apislice -f -n '__fish_seen_subcommand_from render diff apply; and __fish_prev_arg_in --mode' -a 'auto group shard'")
		return strings.Join(lines, "\n") + "\n", nil

	default:
		return "", fmt.Errorf("unsupported shell %q (must be bash, zsh, or fish)", shell)
	}
}
