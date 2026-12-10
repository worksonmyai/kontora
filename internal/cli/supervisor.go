package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	SupervisorURLEnv   = "KONTORA_SUPERVISOR_URL"
	SupervisorTokenEnv = "KONTORA_SUPERVISOR_TOKEN"
)

const supervisorCommands = `Commands for an epic supervisor turn. They act only on the current epic's children.
  inspect                                         show the epic, children and saved decisions
  create --request-id ID --title T [--body-file F] [--base B] [--dep ID]...
  set-base CHILD BRANCH --request-id ID           before the child's first execution
  start CHILD --request-id ID
  retry CHILD --request-id ID                     the one automatic retry of a failed child
  takeover CHILD --commit SHA --request-id ID [--note TEXT]
  publish --request-id ID --title T --body-file F push and reuse or open the approved pull request`

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// SupervisorTool sends one invocation-scoped supervisor operation to the daemon.
func SupervisorTool(args []string, out io.Writer, getenv func(string) string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kontora supervisor <command> [flags]\n\n%s", supervisorCommands)
	}
	if args[0] == "-h" || args[0] == "--help" {
		writeSupervisorHelp(out)
		return nil
	}
	url, token := getenv(SupervisorURLEnv), getenv(SupervisorTokenEnv)
	if url == "" || token == "" {
		return fmt.Errorf("supervisor tools are unavailable: this is not a supervisor turn, or the daemon has no web listener")
	}
	name := args[0]
	fs := flag.NewFlagSet("supervisor "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	requestID := fs.String("request-id", "", "unique request ID")
	title := fs.String("title", "", "title")
	bodyFile := fs.String("body-file", "", "file holding the body")
	base := fs.String("base", "", "base branch")
	commit := fs.String("commit", "", "integrated commit")
	note := fs.String("note", "", "note")
	var deps stringList
	fs.Var(&deps, "dep", "dependency on another child (repeatable)")
	pos, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return err
	}
	var body string
	if *bodyFile != "" {
		data, err := os.ReadFile(*bodyFile)
		if err != nil {
			return fmt.Errorf("read --body-file: %w", err)
		}
		body = string(data)
	}
	arguments, err := supervisorArguments(name, pos, supervisorFlags{title: *title, body: body, base: *base, commit: *commit, note: *note, deps: deps})
	if err != nil {
		return err
	}
	if name != "inspect" && *requestID == "" {
		return fmt.Errorf("--request-id is required; reuse an ID only to repeat a request whose outcome is uncertain")
	}
	payload, err := json.Marshal(map[string]any{"name": name, "request_id": *requestID, "arguments": arguments})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(url, "/")+"/api/supervisor-tool", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("supervisor %s: %w; the outcome may be unknown, repeat with the same --request-id", name, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("supervisor %s refused: %s", name, apiErr.Error)
		}
		return fmt.Errorf("supervisor %s: HTTP %d", name, resp.StatusCode)
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, data, "", "  ") == nil {
		data = append(pretty.Bytes(), '\n')
	}
	_, err = out.Write(data)
	return err
}

type supervisorFlags struct {
	title, body, base, commit, note string
	deps                            []string
}

func supervisorArguments(name string, pos []string, f supervisorFlags) (map[string]any, error) {
	need := func(n int, usage string) error {
		if len(pos) != n {
			return fmt.Errorf("usage: kontora supervisor %s", usage)
		}
		return nil
	}
	switch name {
	case "inspect":
		return map[string]any{}, need(0, "inspect")
	case "create":
		args := map[string]any{"title": f.title, "body": f.body, "base": f.base}
		if len(f.deps) > 0 {
			args["deps"] = f.deps
		}
		return args, need(0, "create --request-id ID --title T [--body-file F] [--base B] [--dep ID]...")
	case "set-base":
		if err := need(2, "set-base CHILD BRANCH --request-id ID"); err != nil {
			return nil, err
		}
		return map[string]any{"child": pos[0], "base": pos[1]}, nil
	case "start", "retry":
		if err := need(1, name+" CHILD --request-id ID"); err != nil {
			return nil, err
		}
		return map[string]any{"child": pos[0]}, nil
	case "takeover":
		if err := need(1, "takeover CHILD --commit SHA --request-id ID [--note TEXT]"); err != nil {
			return nil, err
		}
		return map[string]any{"child": pos[0], "commit": f.commit, "note": f.note}, nil
	case "publish":
		return map[string]any{"title": f.title, "body": f.body}, need(0, "publish --request-id ID --title T --body-file F")
	}
	return nil, fmt.Errorf("unknown supervisor command %q\n%s", name, supervisorCommands)
}

// parseInterspersed accepts flags before and after positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func writeSupervisorHelp(w io.Writer) {
	cmd, _ := LookupCommand("supervisor")
	fmt.Fprintf(w, "Usage: kontora supervisor <command> [flags]\n\n%s\n\n%s\n", cmd.Desc, supervisorCommands)
	WriteUsageFooter(w, "supervisor")
}
