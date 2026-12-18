package assistant

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func classifyBash(command string) Decision {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.KeepComments(true)).Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return DecisionUnknown
	}
	worst := DecisionRead
	// The parser normalizes CR and CRLF, but Bash treats CR as literal data.
	if strings.ContainsRune(command, '\r') {
		worst = DecisionUnknown
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		effect := DecisionRead
		switch node := node.(type) {
		case nil:
			return false
		case *syntax.File, *syntax.BinaryCmd, *syntax.Block, *syntax.Subshell,
			*syntax.Lit, *syntax.SglQuoted, *syntax.DblQuoted:
		case *syntax.Comment:
			// Unlike Bash, the parser consumes a comment's backslash-newline as a continuation.
			if strings.HasSuffix(node.Text, "\\\n") {
				effect = DecisionUnknown
			}
		case *syntax.Stmt:
			if node.Coprocess || node.Disown {
				effect = DecisionUnknown
			}
		case *syntax.CallExpr:
			effect = classifyCall(node)
		case *syntax.Word:
			if _, ok := staticWord(node); !ok {
				effect = DecisionUnknown
			}
		case *syntax.Redirect:
			effect = classifyRedirect(node)
		default:
			effect = DecisionUnknown
		}
		worst = combineEffects(worst, effect)
		// Even unsupported syntax can contain executable substitutions or deletions.
		return true
	})
	return worst
}

func combineEffects(a, b Decision) Decision {
	for _, d := range []Decision{DecisionConnectionOverride, DecisionDelete, DecisionUnknown, DecisionWrite} {
		if a == d || b == d {
			return d
		}
	}
	return DecisionRead
}

func classifyCall(call *syntax.CallExpr) Decision {
	if len(call.Args) < 2 {
		return DecisionUnknown
	}
	// Only the installed command found on the trusted PATH gets verb-based approval.
	if binary, ok := staticWord(call.Args[0]); !ok || binary != "kontora" {
		return DecisionUnknown
	}
	fields := make([]string, len(call.Args)-1)
	effect := DecisionRead
	for i, word := range call.Args[1:] {
		value, ok := staticWord(word)
		if i > 0 && connectionFlag(value, ok) {
			return DecisionConnectionOverride
		}
		if !ok {
			effect = DecisionUnknown
			continue
		}
		fields[i] = value
	}
	switch verb := fields[0]; {
	case verb == "delete":
		return DecisionDelete
	case effect == DecisionUnknown:
		return DecisionUnknown
	case len(fields) == 2 && (fields[1] == "-h" || fields[1] == "--help"):
		// note, summary and new do not treat a help flag after a positional as help.
		return DecisionRead
	case verb == "config" && slices.Contains(fields[1:], "edit"):
		return DecisionWrite
	case verb == "plugin":
		return classifyPlugin(fields[1:])
	case verb == "ls" && slices.ContainsFunc(fields[1:], func(arg string) bool {
		name, _, _ := strings.Cut(arg, "=")
		return name == "--tui" || name == "-tui"
	}):
		// An interactive session can issue writes after the gate approves the shell command.
		return DecisionUnknown
	case verb == "ticket" && len(fields) > 1:
		switch fields[1] {
		case "sources", "lookup", "detail":
			return DecisionRead
		default:
			return DecisionUnknown
		}
	case kontoraReadVerbs[verb]:
		return DecisionRead
	case kontoraWriteVerbs[verb]:
		return DecisionWrite
	default:
		return DecisionUnknown
	}
}

func connectionFlag(word string, literal bool) bool {
	name, ok := strings.CutPrefix(word, "-")
	if !ok {
		return false
	}
	name, _, equals := strings.Cut(strings.TrimPrefix(name, "-"), "=")
	// An equals sign fixes the flag name even if its value is dynamic.
	return (literal || equals) && (name == "url" || name == "token")
}

func classifyRedirect(redir *syntax.Redirect) Decision {
	if redir.N != nil && strings.Trim(redir.N.Value, "0123456789") != "" {
		return DecisionUnknown
	}
	switch redir.Op {
	case syntax.RdrIn, syntax.DplIn:
		return DecisionRead
	case syntax.DplOut:
		if target, ok := staticWord(redir.Word); ok && target == "1" && redir.N != nil && redir.N.Value == "2" {
			return DecisionRead
		}
		return DecisionWrite
	case syntax.RdrOut:
		if target, ok := staticWord(redir.Word); ok && target == "/dev/null" {
			return DecisionRead
		}
		return DecisionWrite
	case syntax.AppOut, syntax.RdrInOut, syntax.RdrClob, syntax.RdrAll, syntax.AppAll:
		return DecisionWrite
	case syntax.AppClob, syntax.RdrAllClob, syntax.AppAllClob, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return DecisionUnknown
	default:
		return DecisionUnknown
	}
}

// staticWord decodes literal quoting without executing code. On expansion it
// returns only the literal prefix, which can still identify a flag name.
func staticWord(word *syntax.Word) (string, bool) {
	var out strings.Builder
	ok := literalParts(&out, word.Parts, false)
	return out.String(), ok
}

func literalParts(out *strings.Builder, parts []syntax.WordPart, quoted bool) bool {
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit:
			for i := 0; i < len(part.Value); i++ {
				c := part.Value[i]
				if c == '\\' && i+1 < len(part.Value) {
					next := part.Value[i+1]
					if !quoted || strings.ContainsRune("$`\"\\\n", rune(next)) {
						i++
						if next != '\n' {
							out.WriteByte(next)
						}
						continue
					}
				}
				if !quoted && strings.ContainsRune("*?[]{}~", rune(c)) {
					return false
				}
				out.WriteByte(c)
			}
		case *syntax.SglQuoted:
			if part.Dollar {
				return false
			}
			out.WriteString(part.Value)
		case *syntax.DblQuoted:
			if part.Dollar || !literalParts(out, part.Parts, true) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
