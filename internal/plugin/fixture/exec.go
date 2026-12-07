package fixture

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
)

func (f *Fixture) exec(_ context.Context, req lua.ExecRequest) (lua.ExecResult, error) {
	result, err := f.match("exec", map[string]any{
		"cmd": req.Args, "dir": req.Dir, "env": req.Env, "stdin": req.Stdin,
		"timeout": req.Timeout.String(), "stdout_tail": req.StdoutTail,
	})
	return result.exec, err
}

func parseExecResult(raw json.RawMessage) (outcome, error) {
	value, err := decodeShape(raw)
	if err != nil {
		return outcome{}, err
	}
	if err := validateFields(value,
		required("code", intRange(0, 255)), required("stdout", is[string]), required("stderr", is[string]),
	); err != nil {
		return outcome{}, err
	}
	var result lua.ExecResult
	err = jsonv2.Unmarshal(raw, &result)
	return outcome{exec: result}, err
}
