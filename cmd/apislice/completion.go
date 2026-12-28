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
	"completion",
	"version",
}

func generateCompletion(shell string) (string, error) {
	cmds := strings.Join(allSubcommands, " ")
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "bash":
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
}
complete -F _apislice_completions apislice
`, cmds), nil

	case "zsh":
		var entries []string
		for _, c := range allSubcommands {
			entries = append(entries, fmt.Sprintf("    '%s'", c))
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
  fi
}
_apislice "$@"
`, strings.Join(entries, "\n")), nil

	case "fish":
		var lines []string
		lines = append(lines, "# fish completion for apislice")
		for _, c := range allSubcommands {
			lines = append(lines, fmt.Sprintf("complete -c apislice -f -n '__fish_use_subcommand' -a '%s'", c))
		}
		lines = append(lines, "complete -c apislice -f -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish'")
		return strings.Join(lines, "\n") + "\n", nil

	default:
		return "", fmt.Errorf("unsupported shell %q (must be bash, zsh, or fish)", shell)
	}
}
