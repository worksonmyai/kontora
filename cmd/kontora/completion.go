package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/worksonmyai/kontora/internal/cli"
)

// Read shell words on stdin so typed credentials never appear in a new argv.
func completeTicketIDs(in io.Reader, out io.Writer) {
	data, err := io.ReadAll(in)
	if err != nil {
		return
	}
	fields := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	words, cursor, ok := completionWords(fields[0], fields[1:])
	if !ok || len(words) == 0 {
		return
	}
	name, args := words[0], words[1:]
	cmd, ok := cli.LookupCommand(name)
	if ok && len(cmd.Subcommands) > 0 && len(args) > 0 {
		cmd, ok = cli.LookupCommand(name + " " + args[0])
		args = args[1:]
		if cursor >= 0 {
			if cursor == 0 {
				return
			}
			cursor--
		}
	}
	if !ok || !cmd.TicketID {
		return
	}

	configPath, ticketsDir, ok := completionStore(cmd, args, cursor)
	if !ok {
		return
	}
	opts := cli.ListOpts{ShowClosed: true}
	var listing cli.Listing
	if remoteModeRequested() {
		if !cmd.Remote {
			return
		}
		rc := remoteClient(os.Getenv("KONTORA_URL"), os.Getenv("KONTORA_TOKEN"))
		rows, _, err := rc.ListAllTickets()
		if err != nil {
			return
		}
		listing = remoteListing(rows, opts)
	} else {
		items, err := cli.LocalItems(mustLoadStoreConfig(configPath, ticketsDir))
		if err != nil {
			return
		}
		listing = cli.FilterList(items, opts)
	}
	for _, row := range listing.Items {
		if !strings.ContainsAny(row.ID, "\r\n\t ") {
			fmt.Fprintln(out, row.ID)
		}
	}
}

// A negative cursor means the shell has already selected a ticket position.
func completionWords(shell string, fields []string) ([]string, int, bool) {
	switch shell {
	case "bash":
		if len(fields) != 2 || !strings.HasPrefix(fields[0], fields[1]) {
			return nil, -1, false
		}
		return bashCompletionWords(fields[0], len(fields[1]))
	case "zsh":
		for i, word := range fields {
			var ok bool
			fields[i], ok = literalCompletionWord(word, false)
			if !ok {
				return nil, -1, false
			}
		}
	case "fish":
	default:
		return nil, -1, false
	}
	return fields, -1, true
}

// Bash splits COMP_WORDS on characters like '=' and ':'. Parse the original
// line instead so an empty inline value cannot swallow the next option.
func bashCompletionWords(line string, point int) ([]string, int, bool) {
	if strings.ContainsAny(line, "\r\n") {
		return nil, -1, false
	}
	file, err := syntax.NewParser(syntax.KeepComments(true)).Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) != 1 || len(file.Last) != 0 {
		return nil, -1, false
	}
	stmt := file.Stmts[0]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(stmt.Redirs) != 0 || len(stmt.Comments) != 0 || stmt.Semicolon.IsValid() || stmt.Negated {
		return nil, -1, false
	}

	words := make([]string, 0, len(call.Args)+1)
	cursor := -1
	for _, word := range call.Args {
		start, end := int(word.Pos().Offset()), int(word.End().Offset())
		if cursor < 0 && point <= end {
			cursor = len(words)
			if point < start {
				words = append(words, "")
			}
		}
		value, ok := literalCompletionWord(line[start:end], true)
		if !ok {
			return nil, -1, false
		}
		words = append(words, value)
	}
	if cursor < 0 {
		cursor = len(words)
		words = append(words, "")
	}
	if cursor < 2 || filepath.Base(words[0]) != "kontora" {
		return nil, -1, false
	}
	return words[1:], cursor - 2, true
}

// Remove shell quotes and escapes without evaluating expansions.
func literalCompletionWord(word string, bash bool) (string, bool) {
	var value strings.Builder
	var quote byte
	for i := 0; i < len(word); i++ {
		c := word[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == '\'':
			value.WriteByte(c)
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case c == '\\':
			if i+1 == len(word) {
				return "", false
			}
			next := word[i+1]
			if quote == '"' && !strings.ContainsRune("\\\"$`\n", rune(next)) {
				value.WriteByte(c)
				continue
			}
			if next != '\n' {
				value.WriteByte(next)
			}
			i++
		case c == '$' || c == '`':
			return "", false
		case bash && (c == '!' || (quote == 0 && strings.ContainsRune("*?[]{}~()<>", rune(c)))):
			return "", false
		default:
			value.WriteByte(c)
		}
	}
	return value.String(), quote == 0
}

func completionStore(cmd cli.Command, args []string, cursor int) (configPath, ticketsDir string, ok bool) {
	flags := make(map[string]bool)
	for _, f := range cmd.AllFlags() {
		flags[f.Name] = f.TakesValue()
		if f.Short != "" {
			flags[f.Short] = f.TakesValue()
		}
	}
	configPath = defaultConfigPath()
	atTicket := cursor < 0
	positional := 0
	forcePositional := false
	for i := 0; i < len(args); i++ {
		word := args[i]
		option, isFlag := strings.CutPrefix(word, "-")
		if forcePositional || !isFlag || option == "" {
			if i == cursor && (positional == 0 || cmd.RestTakesTicketIDs()) {
				atTicket = true
			}
			positional++
			forcePositional = false
			continue
		}
		if word == "--" {
			// parseArgs takes one positional after '--', then resumes parsing flags.
			forcePositional = true
			continue
		}
		key, value, inline := strings.Cut(strings.TrimPrefix(option, "-"), "=")
		takesValue, known := flags[key]
		if !known || key == "url" || key == "token" || key == "operator-token" {
			return "", "", false
		}
		if takesValue && !inline {
			i++
			// A separate option-like word might be a missing value followed by
			// a connection override. Do not guess which one the user meant.
			if i == len(args) || (args[i] != "-" && strings.HasPrefix(args[i], "-")) {
				return "", "", false
			}
			value = args[i]
		} else if !takesValue && inline {
			if _, err := strconv.ParseBool(value); err != nil {
				return "", "", false
			}
		}
		switch key {
		case "config":
			configPath = value
		case "tickets-dir":
			ticketsDir = value
		}
	}
	return configPath, ticketsDir, atTicket
}
