package lua

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	glua "github.com/yuin/gopher-lua"
)

const (
	maxExecStream        = 1 << 20
	execGroupStopTimeout = time.Second
	execCancelWait       = 2 * time.Second
)

type execCallKey struct{}
type execCallState struct{ uncertain error }

type execRequest struct {
	args               []string
	dir, stdin         string
	baseEnv, overrides []string
	pwdOverride        bool
	stdoutTail         int
}

type execResult struct {
	code           int
	stdout, stderr string
}

// ExecRequest contains the explicit options. Timeout is not clamped to the call deadline.
type ExecRequest struct {
	Args       []string
	Dir        string
	Env        map[string]string
	Stdin      string
	Timeout    time.Duration
	StdoutTail int
}

type ExecResult struct {
	Code   int    `json:"code"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

func packageExec(opts Options) glua.LGFunction {
	command := execCommand(opts.Env, opts.Exec)
	return func(L *glua.LState) int {
		options := L.CheckTable(1)
		if options.RawGetString("profile") == glua.LNil {
			return command(L)
		}
		checkHostOptionKeys(L, options, "profile", "args", "timeout")
		if opts.ProviderExec == nil {
			L.RaiseError("executable profile unavailable")
		}
		profile := hostOption[glua.LString](L, options, "profile")
		args := execArgs(L, options, "args")
		ctx, cancel := hostTimeout(L, options, 0)
		defer cancel()
		got, err := opts.ProviderExec(ctx, pluginwire.ProviderExecRequest{Profile: string(profile), Args: args})
		return pushExecResult(L, got, err)
	}
}

func execArgs(state *glua.LState, options *glua.LTable, name string) []string {
	list := hostOption[*glua.LTable](state, options, name)
	if list == nil {
		if name == "cmd" {
			state.RaiseError("cmd must be a nonempty list of strings")
		}
		state.RaiseError("args must be a list of strings")
	}
	items, err := tableArray[glua.LString](state.Context(), list, name)
	if err != nil {
		state.RaiseError("%s", err)
	}
	args := make([]string, len(items))
	for i, item := range items {
		args[i] = string(item)
	}
	return args
}

func execCommand(baseEnv []string, scripted func(context.Context, ExecRequest) (ExecResult, error)) glua.LGFunction {
	return func(L *glua.LState) int {
		options := checkHostOptions(L, "cmd", "dir", "env", "stdin", "timeout", "stdout_tail")
		tail := hostOption[glua.LNumber](L, options, "stdout_tail")
		if options.RawGetString("stdout_tail") != glua.LNil && (tail < 1 || tail > maxExecStream || tail != glua.LNumber(int(tail))) {
			L.RaiseError("stdout_tail must be an integer from 1 to %d bytes", maxExecStream)
		}
		args := execArgs(L, options, "cmd")
		if len(args) == 0 || args[0] == "" {
			L.RaiseError("cmd[1] must be a nonempty executable name or path")
		}
		dir := hostOption[glua.LString](L, options, "dir")
		if strings.ContainsRune(string(dir), '\x00') {
			L.RaiseError("dir must not contain NUL bytes")
		}
		stdin := hostOption[glua.LString](L, options, "stdin")
		vars := hostStringMap(L, options, "env")
		for key, value := range vars {
			if key == "" || strings.ContainsRune(key, '=') {
				L.RaiseError("env keys must be nonempty and must not contain '='")
			}
			if strings.ContainsRune(key, '\x00') || strings.ContainsRune(value, '\x00') {
				L.RaiseError("env keys and values must not contain NUL bytes")
			}
		}
		var timeout time.Duration
		if options.RawGetString("timeout") != glua.LNil {
			var err error
			timeout, err = time.ParseDuration(string(hostOption[glua.LString](L, options, "timeout")))
			if err != nil || timeout <= 0 {
				L.RaiseError("timeout must be a positive duration string such as %q", "30s")
			}
		}
		ctx := L.Context()
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		request := ExecRequest{Args: args, Dir: string(dir), Env: vars, Stdin: string(stdin), Timeout: timeout, StdoutTail: int(tail)}
		var got ExecResult
		var err error
		if scripted != nil {
			got, err = scripted(ctx, request)
		} else {
			got, err = runLiveExec(ctx, baseEnv, request)
		}
		return pushExecResult(L, got, err)
	}
}

func pushExecResult(state *glua.LState, got ExecResult, err error) int {
	if err != nil {
		if call, _ := state.Context().Value(execCallKey{}).(*execCallState); call != nil && errors.Is(err, process.ErrTerminationUncertain) {
			call.uncertain = err
		}
		state.RaiseError("k.exec: %s", err)
	}
	result := state.CreateTable(0, 3)
	result.RawSetString("code", glua.LNumber(got.Code))
	result.RawSetString("stdout", glua.LString(got.Stdout))
	result.RawSetString("stderr", glua.LString(got.Stderr))
	state.Push(result)
	return 1
}

func runLiveExec(ctx context.Context, baseEnv []string, r ExecRequest) (ExecResult, error) {
	overrides := make([]string, 0, len(r.Env))
	for key, value := range r.Env {
		overrides = append(overrides, key+"="+value)
	}
	_, pwdOverride := r.Env["PWD"]
	request := execRequest{
		args: r.Args, dir: r.Dir, stdin: r.Stdin, baseEnv: baseEnv, overrides: overrides,
		pwdOverride: pwdOverride, stdoutTail: r.StdoutTail,
	}
	got, err := awaitExec(ctx, request.run)
	return ExecResult{Code: got.code, Stdout: got.stdout, Stderr: got.stderr}, err
}

func awaitExec(ctx context.Context, run func(context.Context) (execResult, error)) (execResult, error) {
	type outcome struct {
		result  execResult
		err     error
		failure any
	}
	done := make(chan outcome, 1)
	// The worker owns cleanup, even if a blocked Start outlasts the cancellation wait.
	go func() {
		var out outcome
		defer func() {
			out.failure = recover()
			done <- out
		}()
		out.result, out.err = run(ctx)
	}()
	result := func(out outcome) (execResult, error) {
		if out.failure != nil {
			return execResult{}, fmt.Errorf("%w: recovered command worker panic: %v", process.ErrTerminationUncertain, out.failure)
		}
		return out.result, out.err
	}
	select {
	case out := <-done:
		return result(out)
	case <-ctx.Done():
		timer := time.NewTimer(execCancelWait)
		defer timer.Stop()
		select {
		case out := <-done:
			_, err := result(out)
			if errors.Is(err, ctx.Err()) {
				return execResult{}, err
			}
			return execResult{}, errors.Join(ctx.Err(), err)
		case <-timer.C:
			return execResult{}, errors.Join(ctx.Err(), process.ErrTerminationUncertain)
		}
	}
}

func (r execRequest) run(ctx context.Context) (execResult, error) {
	if err := ctx.Err(); err != nil {
		return execResult{}, err
	}
	inherited := r.baseEnv
	if inherited == nil {
		inherited = os.Environ()
	}
	if r.dir != "" && !r.pwdOverride {
		pwd := r.dir
		if !filepath.IsAbs(pwd) {
			cwd, err := os.Getwd()
			if err != nil {
				return execResult{}, err
			}
			pwd = cwd + string(filepath.Separator) + pwd
		}
		r.overrides = append(r.overrides, "PWD="+pwd)
	}
	env, err := process.SanitizeEnvironment(inherited, r.overrides, nil)
	if err != nil {
		return execResult{}, errors.New("base environment entries must be NAME=value, with a nonempty name and no NUL bytes")
	}
	path, err := execPath(ctx, r.args[0], env)
	if err != nil {
		return execResult{}, err
	}
	cmd := exec.Command(path, r.args[1:]...)
	cmd.Args[0] = r.args[0]
	cmd.Dir, cmd.Env = r.dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return runExec(ctx, cmd, r.stdin, r.stdoutTail)
}

func execPath(ctx context.Context, name string, env []string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		return name, nil
	}
	for _, entry := range env {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			for _, dir := range filepath.SplitList(path) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				if !filepath.IsAbs(dir) {
					continue
				}
				if found, err := exec.LookPath(dir + string(filepath.Separator) + name); err == nil {
					return found, nil
				}
			}
			break
		}
	}
	return "", fmt.Errorf("executable %q not found in absolute PATH directories; relative entries are ignored", name)
}

func runExec(ctx context.Context, cmd *exec.Cmd, stdin string, stdoutTail int) (execResult, error) {
	outR, outW, err := os.Pipe()
	if err != nil {
		return execResult{}, err
	}
	defer outR.Close()
	defer outW.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		return execResult{}, err
	}
	defer errR.Close()
	defer errW.Close()
	cmd.Stdout, cmd.Stderr = outW, errW

	var inR *os.File
	if stdin != "" {
		var inW *os.File
		inR, inW, err = os.Pipe()
		if err != nil {
			return execResult{}, err
		}
		defer inR.Close()
		defer inW.Close()
		cmd.Stdin = inR
		go func() {
			defer inW.Close()
			// Commands may exit without reading all of stdin.
			_, _ = io.WriteString(inW, stdin)
		}()
	}
	if err := ctx.Err(); err != nil {
		return execResult{}, err
	}
	if err := cmd.Start(); err != nil {
		return execResult{}, err
	}
	_ = outW.Close()
	_ = errW.Close()
	if inR != nil {
		_ = inR.Close()
	}

	exited := make(chan error, 1)
	go func() {
		exited <- awaitExecExit(cmd.Process.Pid)
		close(exited)
	}()
	result, drainErr := collectExec(ctx, exited, outR, errR, stdoutTail)
	// Reap only after signaling so the operating system cannot reuse the group ID.
	killErr := stopExecGroup(cmd.Process.Pid)
	if killErr != nil {
		_ = cmd.Process.Kill()
	}
	observerErr := <-exited
	waitErr := cmd.Wait()
	if killErr == nil {
		killErr = confirmExecGroupStopped(cmd.Process.Pid)
	}
	if killErr != nil {
		killErr = errors.Join(process.ErrTerminationUncertain, killErr)
	}
	if err := errors.Join(drainErr, killErr, observerErr); err != nil {
		return execResult{}, err
	}
	if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			result.code = 128 + int(status.Signal())
		} else {
			result.code = exit.ExitCode()
		}
		return result, nil
	}
	return result, waitErr
}

func collectExec(ctx context.Context, exited <-chan error, stdout, stderr *os.File, stdoutTail int) (execResult, error) {
	out, errOut := drainExecStream(stdout, stdoutTail), drainExecStream(stderr, 0)
	var result execResult
	for exited != nil || out != nil || errOut != nil {
		select {
		case err := <-exited:
			if err != nil {
				return execResult{}, fmt.Errorf("observe command exit: %w", err)
			}
			exited = nil
		case stream := <-out:
			if stream.err != nil {
				return execResult{}, fmt.Errorf("read stdout: %w", stream.err)
			}
			result.stdout, out = stream.data, nil
		case stream := <-errOut:
			if stream.err != nil {
				return execResult{}, fmt.Errorf("read stderr: %w", stream.err)
			}
			result.stderr, errOut = stream.data, nil
		case <-ctx.Done():
			return execResult{}, ctx.Err()
		}
	}
	return result, ctx.Err()
}

func stopExecGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	// Darwin can report EPERM for a group with no live members.
	if errors.Is(err, syscall.EPERM) && execGroupEmpty(pid) {
		return nil
	}
	return fmt.Errorf("kill command process group: %w", err)
}

func confirmExecGroupStopped(pgid int) error {
	deadline := time.Now().Add(execGroupStopTimeout)
	for {
		err := syscall.Kill(-pgid, 0)
		if errors.Is(err, syscall.ESRCH) || execGroupEmpty(pgid) {
			return nil
		}
		if err != nil && !errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("inspect command process group: %w", err)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("command process group %d still has unconfirmed members after SIGKILL", pgid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type execOutput struct {
	data string
	err  error
}

func drainExecStream(file *os.File, tail int) <-chan execOutput {
	done := make(chan execOutput, 1)
	go func() {
		stream := execStream{tail: tail}
		_, err := io.Copy(&stream, file)
		data := stream.buf.String()
		if tail > 0 {
			// A byte limit can split a UTF-8 character at the start of the tail.
			data = strings.ToValidUTF8(data, "")
		}
		done <- execOutput{data, err}
	}()
	return done
}

type execStream struct {
	buf  bytes.Buffer
	tail int
}

func (s *execStream) Write(p []byte) (int, error) {
	n := len(p)
	switch {
	case s.tail == 0:
		p = p[:min(n, maxExecStream-s.buf.Len())]
	case n >= s.tail:
		s.buf.Reset()
		p = p[n-s.tail:]
	default:
		s.buf.Next(max(0, s.buf.Len()+n-s.tail))
	}
	_, _ = s.buf.Write(p)
	return n, nil
}
