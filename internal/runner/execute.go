package runner

import (
	"errors"
	"io"
	"os/exec"

	"github.com/okutils/okenv/internal/failure"
)

type (
	BeforeHook  func(index int) error
	IgnoredHook func(index int, err error) error
	Hooks       struct {
		Before  BeforeHook
		Ignored IgnoredHook
	}
)

func Execute(executionPlan *Plan, stdin io.Reader, stdout, stderr io.Writer, hooks Hooks) error {
	for index, command := range executionPlan.Commands {
		wrap := func(kind failure.Kind, err error) error {
			return &failure.Error{Kind: kind, Script: executionPlan.Script, Command: index + 1, Err: err}
		}
		if hooks.Before != nil {
			if err := hooks.Before(index); err != nil {
				return wrap(failure.Own, err)
			}
		}
		process := exec.Command(command.Command, command.Args...)
		process.Dir = command.Cwd
		process.Env = command.environment
		process.Stdin = stdin
		process.Stdout = stdout
		process.Stderr = stderr
		if err := process.Run(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return wrap(failure.Start, err)
			}
			if exit.ExitCode() < 0 || !command.IgnoreError {
				return wrap(failure.Exit, err)
			}
			if hooks.Ignored != nil {
				if hookError := hooks.Ignored(index, err); hookError != nil {
					return wrap(failure.Own, hookError)
				}
			}
		}
	}
	return nil
}
