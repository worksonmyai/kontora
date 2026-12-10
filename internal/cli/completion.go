package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// SupportedShells lists the shells Completion can generate a script for.
var SupportedShells = []string{"bash", "fish", "zsh"}

// Completion writes a shell completion script to w.
func Completion(shell string, w io.Writer) error {
	var script string
	switch shell {
	case "bash":
		script = bashCompletion()
	case "fish":
		script = fishCompletion()
	case "zsh":
		script = zshCompletion()
	default:
		return fmt.Errorf("unsupported shell: %s (supported: %s)", shell, strings.Join(SupportedShells, ", "))
	}
	_, err := io.WriteString(w, script)
	return err
}

// AllFlags lists the command's own flags and its shared flags.
func (cmd Command) AllFlags() []Flag {
	flags := slices.Clone(cmd.Flags)
	if cmd.Config {
		flags = append(flags, Flag{Name: "config", Desc: "Config file path", Value: "path"})
	}
	if cmd.Store {
		flags = append(flags, Flag{Name: "tickets-dir", Desc: "Tickets directory (overrides config and environment)", Value: "path"})
	}
	if cmd.Remote {
		flags = append(flags,
			Flag{Name: "url", Desc: "Remote daemon URL (enables remote mode)", Value: "text"},
			Flag{Name: "token", Desc: "Bearer token for the remote daemon", Value: "text"},
		)
	}
	return flags
}

// ticketIDCommands returns the verbs whose first positional is a ticket ID.
func ticketIDCommands() []string {
	var names []string
	for _, cmd := range Commands {
		if cmd.TicketID {
			names = append(names, cmd.Name)
		}
	}
	return names
}

// RestTakesTicketIDs reports whether positionals after the first are ticket IDs.
// Args spells those with an _ID suffix ("DEPENDENCY_ID", "TICKET_ID...").
func (cmd Command) RestTakesTicketIDs() bool {
	return cmd.TicketID && strings.HasSuffix(strings.TrimSuffix(cmd.Args, "..."), "_ID")
}

// completionCommands is the Commands table plus the help verb the dispatcher
// handles itself, so no generator has to name help on its own.
func completionCommands() []Command {
	return append(slices.Clone(Commands), Command{Name: "help", Desc: "Show usage"})
}

func subcommandNames(cmd Command) []string {
	names := make([]string, 0, len(cmd.Subcommands))
	for _, child := range cmd.Subcommands {
		names = append(names, child.Name)
	}
	return names
}

func completionScopes() []Command {
	var scopes []Command
	for _, cmd := range Commands {
		scopes = append(scopes, cmd)
		for _, child := range cmd.Subcommands {
			child.Name = cmd.Name + "/" + child.Name
			scopes = append(scopes, child)
		}
	}
	return scopes
}

// fishCompletion renders the fish script from the Commands table, so a command
// or flag added there is offered without a second edit here.
func fishCompletion() string {
	var b strings.Builder

	b.WriteString(`# kontora fish completions
# Install: kontora completion fish | source
# Persist: kontora completion fish > ~/.config/fish/completions/kontora.fish

# Disable file completions by default
complete -c kontora -f

# Top-level commands
`)
	for _, cmd := range completionCommands() {
		fmt.Fprintf(&b, "complete -c kontora -n __fish_use_subcommand -a %s -d '%s'\n", cmd.Name, fishQuote(cmd.Desc))
	}

	b.WriteString("\n# Subcommands\n")
	for _, cmd := range Commands {
		for _, sub := range cmd.Subcommands {
			fmt.Fprintf(&b, "complete -c kontora -n '__kontora_command %s; and test (count (commandline -opc)) -eq 2' -a %s -d '%s'\n", cmd.Name, sub.Name, fishQuote(sub.Desc))
		}
	}

	b.WriteString("\n# Per-command flags\n")
	for _, cmd := range completionScopes() {
		for _, f := range cmd.AllFlags() {
			b.WriteString(fishFlag(strings.ReplaceAll(cmd.Name, "/", " "), f) + "\n")
		}
	}

	b.WriteString(`
# Match the command path, not a child name that also names a ticket command.
function __kontora_command
    set -l tokens (commandline -opc)
    test "$tokens[2]" = "$argv[1]"; or return 1
    if test (count $argv) -gt 1
        test "$tokens[3]" = "$argv[2]"
    end
end

function __kontora_ticket_ids
    set -l tokens (commandline -op)
    printf '%s\0' fish $tokens[2..-1] | kontora __complete-ticket-ids 2>/dev/null
end
`)
	fmt.Fprintf(&b, "set -l __kontora_id_cmds %s\n", strings.Join(ticketIDCommands(), " "))
	b.WriteString(`for cmd in $__kontora_id_cmds
    complete -c kontora -n "__kontora_command $cmd" -a '(__kontora_ticket_ids)'
end
`)

	return b.String()
}

// fishFlag renders one `complete` line. Long names use -l, single characters use
// -s, matching how fish distinguishes --flag from -f.
func fishFlag(cmd string, f Flag) string {
	var b strings.Builder
	fmt.Fprintf(&b, "complete -c kontora -n '__kontora_command %s'", cmd)
	if len(f.Name) == 1 {
		fmt.Fprintf(&b, " -s %s", f.Name)
	} else {
		fmt.Fprintf(&b, " -l %s", f.Name)
	}
	if f.Short != "" {
		fmt.Fprintf(&b, " -s %s", f.Short)
	}
	fmt.Fprintf(&b, " -d '%s'", fishQuote(f.Desc))

	switch {
	case len(f.Choices) > 0:
		fmt.Fprintf(&b, " -x -a '%s'", strings.Join(f.Choices, " "))
	case f.Value == "path":
		b.WriteString(" -r -F")
	case f.TakesValue():
		b.WriteString(" -r")
	}
	return b.String()
}

// fishQuote escapes a description for a single-quoted fish string.
func fishQuote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s)
}

// zshCompletion renders the zsh script from the Commands table. The output is
// an autoloadable _kontora file that also works when sourced directly.
func zshCompletion() string {
	var b strings.Builder

	b.WriteString(`#compdef kontora
# kontora zsh completions
# Install: kontora completion zsh > "${fpath[1]}/_kontora"
# Session: source <(kontora completion zsh)

__kontora_ticket_ids() {
    local -a ids
    ids=( ${(f)"$(printf '%s\0' zsh "${kontora_words[@]}" | kontora __complete-ticket-ids 2>/dev/null)"} )
    _describe -t tickets ticket ids
}

_kontora() {
    local context state state_descr line curcontext=$curcontext
    typeset -A opt_args
    local -a commands kontora_words
    kontora_words=("${words[@]:1}")
    commands=(
`)
	for _, cmd := range completionCommands() {
		fmt.Fprintf(&b, "        %s\n", zshQuote(cmd.Name+":"+cmd.Desc))
	}
	b.WriteString(`    )

    _arguments -C '1: :->command' '*:: :->args' && return

    local command=$words[1]
    case "$command/$words[2]" in
`)
	for _, cmd := range Commands {
		if len(cmd.Subcommands) == 0 {
			continue
		}
		var paths []string
		for _, child := range cmd.Subcommands {
			paths = append(paths, cmd.Name+"/"+child.Name)
		}
		fmt.Fprintf(&b, "        %s) command=\"$command/$words[2]\"; words=(\"${words[@]:1}\"); (( CURRENT-- )) ;;\n", strings.Join(paths, "|"))
	}
	b.WriteString(`    esac

    case $state in
        command)
            _describe -t commands 'kontora command' commands && return
            ;;
        args)
            case $command in
`)
	for _, cmd := range completionScopes() {
		specs := zshSpecs(cmd)
		if len(specs) == 0 {
			continue
		}
		fmt.Fprintf(&b, "                %s)\n                    _arguments \\\n", cmd.Name)
		for i, spec := range specs {
			cont := " \\"
			if i == len(specs)-1 {
				cont = ""
			}
			fmt.Fprintf(&b, "                        %s%s\n", spec, cont)
		}
		b.WriteString("                    ;;\n")
	}
	b.WriteString(`            esac
            ;;
    esac
}

if [[ $funcstack[1] == _kontora ]]; then
    _kontora "$@"
else
    compdef _kontora kontora
fi
`)
	return b.String()
}

// zshSpecs renders the _arguments specs for one verb: its flags first, then the
// positionals it takes.
func zshSpecs(cmd Command) []string {
	var specs []string
	for _, f := range cmd.AllFlags() {
		for _, name := range flagSpellings(f) {
			specs = append(specs, zshQuote(zshFlagSpec(f, name)))
		}
	}
	switch {
	case cmd.TicketID:
		specs = append(specs, "'1:ticket:__kontora_ticket_ids'")
	case len(cmd.Subcommands) > 0:
		specs = append(specs, fmt.Sprintf("'1:subcommand:(%s)'", strings.Join(subcommandNames(cmd), " ")))
	}
	// Without a rest spec zsh has nothing left to offer past the first
	// positional and completes the common prefix of the flags instead, which
	// rewrites the line to "kontora move kon-aaa --".
	switch {
	case cmd.RestTakesTicketIDs():
		specs = append(specs, "'*:ticket:__kontora_ticket_ids'")
	case cmd.Args == "REF":
		specs = append(specs, "'1:automation reference:'")
	case cmd.Args != "":
		specs = append(specs, "'*:arg:_default'")
	}
	return specs
}

// flagSpellings returns every dashed spelling of a flag, short form first.
func flagSpellings(f Flag) []string {
	names := []string{dashed(f.Name)}
	if f.Short != "" {
		names = append([]string{dashed(f.Short)}, names...)
	}
	return names
}

// dashed spells a flag the way the shells expect: one dash for a single
// character, two for a word.
func dashed(name string) string {
	if len(name) == 1 {
		return "-" + name
	}
	return "--" + name
}

// zshFlagSpec renders one _arguments spec. A flag with two spellings carries an
// exclusion list so zsh stops offering the other one.
func zshFlagSpec(f Flag, name string) string {
	var b strings.Builder
	if f.Short != "" {
		fmt.Fprintf(&b, "(%s)", strings.Join(flagSpellings(f), " "))
	}
	if f.Name == "config" || f.Name == "tickets-dir" {
		// Without '*', _arguments counts a repeated store selector as a positional.
		b.WriteByte('*')
	}
	b.WriteString(name)
	if f.TakesValue() {
		// The "=" suffix is what makes zsh recognise --flag=value, which Go's
		// flag package accepts. Without it that word counts as a positional and
		// every later completion on the line is off by one.
		b.WriteString("=")
	}
	fmt.Fprintf(&b, "[%s]", zshEscape(f.Desc))
	switch {
	case len(f.Choices) > 0:
		fmt.Fprintf(&b, ":value:(%s)", strings.Join(f.Choices, " "))
	case f.Value == "path":
		b.WriteString(":path:_files")
	case f.TakesValue():
		b.WriteString(":value:")
	}
	return b.String()
}

// zshEscape hides the brackets that would end an _arguments description early.
func zshEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`).Replace(s)
}

// zshQuote wraps a spec in single quotes.
func zshQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// bashCompletion renders the bash script from the Commands table. kontora takes
// no flags before the verb, so the verb is always COMP_WORDS[1].
func bashCompletion() string {
	var b strings.Builder

	b.WriteString(`# kontora bash completions
# Install: kontora completion bash > ~/.local/share/bash-completion/completions/kontora
# Session: source <(kontora completion bash)

__kontora_ticket_ids() {
    local id
    while IFS= read -r id; do
        if [[ "$id" == "$cur"* ]]; then
            COMPREPLY+=("$id")
        fi
    done < <(printf '%s\0' bash "$COMP_LINE" "$line_prefix" | kontora __complete-ticket-ids 2>/dev/null)
}

# __kontora_files completes a path. IFS keeps a name containing spaces in one
# candidate; compopt, which bash 3.2 does not have, adds the trailing slash.
__kontora_files() {
    local IFS=$'\n'
    COMPREPLY=( $(compgen -f -- "$cur") )
    [[ $(type -t compopt) == builtin ]] && compopt -o filenames 2>/dev/null
    return 0
}

# __kontora_positional prints the 1-based index of the word under the cursor
# among the verb's positionals, skipping flags and the values they take.
__kontora_positional() {
    local value_flags=" $1 " i n=0 w
    for (( i = start; i < COMP_CWORD; i++ )); do
        w="${COMP_WORDS[i]}"
        case "$w" in
            =) ;;
            -*)
                if [[ "$w" != *=* && "$value_flags" == *" $w "* ]]; then
                    if [[ "${COMP_WORDS[i+1]}" == "=" ]]; then
                        i=$((i+2))
                    else
                        i=$((i+1))
                    fi
                fi
                ;;
            *) n=$((n+1)) ;;
        esac
    done
    printf '%s' "$((n+1))"
}

_kontora() {
    local cur prev cmd flags value_flags start=2 line_prefix
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    line_prefix="${COMP_LINE:0:COMP_POINT}"
    # Bash 5 splits '=' into a separate word. A space after '=' starts a new
    # argument; it does not put the cursor in the inline value.
    if [[ "$cur" == -*=* ]]; then
        prev="${cur%%=*}"
        cur="${cur#*=}"
    elif [[ COMP_CWORD -gt 1 && "$cur" == "=" ]]; then
        cur=""
    elif [[ COMP_CWORD -gt 1 && "$prev" == "=" && "$line_prefix" == *"=$cur" ]]; then
        prev="${COMP_WORDS[COMP_CWORD-2]}"
    fi

    if (( COMP_CWORD == 1 )); then
`)
	cmds := completionCommands()
	names := make([]string, 0, len(cmds))
	for _, cmd := range cmds {
		names = append(names, cmd.Name)
	}
	fmt.Fprintf(&b, "        COMPREPLY=( $(compgen -W %q -- \"$cur\") )\n", strings.Join(names, " "))
	b.WriteString(`        return
    fi

    cmd="${COMP_WORDS[1]}"
    case "$cmd/${COMP_WORDS[2]}" in
`)
	for _, cmd := range Commands {
		if len(cmd.Subcommands) == 0 {
			continue
		}
		var paths []string
		for _, child := range cmd.Subcommands {
			paths = append(paths, cmd.Name+"/"+child.Name)
		}
		fmt.Fprintf(&b, "        %s) cmd=\"$cmd/${COMP_WORDS[2]}\"; start=3 ;;\n", strings.Join(paths, "|"))
	}
	b.WriteString(`    esac
    flags=""
    value_flags=""

    case "$cmd" in
`)
	for _, cmd := range completionScopes() {
		flags := cmd.AllFlags()
		if len(flags) == 0 {
			continue
		}
		fmt.Fprintf(&b, "        %s)\n", cmd.Name)
		for _, line := range bashValueCase(flags) {
			b.WriteString("            " + line + "\n")
		}
		var spellings, valued []string
		for _, f := range flags {
			spellings = append(spellings, flagSpellings(f)...)
			if f.TakesValue() {
				valued = append(valued, flagSpellings(f)...)
			}
		}
		fmt.Fprintf(&b, "            flags=%q\n", strings.Join(spellings, " "))
		fmt.Fprintf(&b, "            value_flags=%q\n            ;;\n", strings.Join(valued, " "))
	}
	b.WriteString(`    esac

    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "$flags" -- "$cur") )
        return
    fi

    case "$cmd" in
`)
	if ids := ticketIDCommands(); len(ids) > 0 {
		fmt.Fprintf(&b, "        %s)\n            __kontora_ticket_ids\n            ;;\n",
			strings.Join(ids, "|"))
	}
	for _, cmd := range Commands {
		if len(cmd.Subcommands) == 0 {
			continue
		}
		fmt.Fprintf(&b, "        %s)\n            if [[ $(__kontora_positional \"$value_flags\") == 1 ]]; then\n                COMPREPLY=( $(compgen -W %q -- \"$cur\") )\n            fi\n            ;;\n",
			cmd.Name, strings.Join(subcommandNames(cmd), " "))
	}
	b.WriteString(`    esac
    return 0
}

complete -F _kontora kontora
`)
	return b.String()
}

// bashValueCase renders the `case "$prev"` that completes a flag's argument.
// Flags are grouped by what they accept so the branch stays one line each.
func bashValueCase(flags []Flag) []string {
	var paths []string
	var opaque []string
	choices := map[string][]string{}
	var choiceOrder []string
	for _, f := range flags {
		if !f.TakesValue() {
			continue
		}
		names := flagSpellings(f)
		switch {
		case len(f.Choices) > 0:
			key := strings.Join(f.Choices, " ")
			if _, ok := choices[key]; !ok {
				choiceOrder = append(choiceOrder, key)
			}
			choices[key] = append(choices[key], names...)
		case f.Value == "path":
			paths = append(paths, names...)
		default:
			opaque = append(opaque, names...)
		}
	}
	if len(paths) == 0 && len(opaque) == 0 && len(choiceOrder) == 0 {
		return nil
	}

	lines := []string{`case "$prev" in`}
	for _, key := range choiceOrder {
		lines = append(lines, fmt.Sprintf("    %s) COMPREPLY=( $(compgen -W %q -- \"$cur\") ); return ;;",
			strings.Join(choices[key], "|"), key))
	}
	if len(paths) > 0 {
		lines = append(lines, fmt.Sprintf(`    %s) __kontora_files; return ;;`, strings.Join(paths, "|")))
	}
	if len(opaque) > 0 {
		// The flag wants a value we cannot guess; returning stops bash from
		// offering the command's flags in the value position.
		lines = append(lines, fmt.Sprintf(`    %s) return ;;`, strings.Join(opaque, "|")))
	}
	return append(lines, "esac")
}
