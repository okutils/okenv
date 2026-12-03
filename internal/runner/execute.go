package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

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
		ctx := context.Background()
		cancel := func() {}
		if command.Timeout != nil {
			duration, err := time.ParseDuration(*command.Timeout)
			if err != nil {
				return wrap(failure.Own, err)
			}
			if duration <= 0 {
				return wrap(failure.Timeout, fmt.Errorf("timed out after %s", *command.Timeout))
			}
			ctx, cancel = context.WithTimeout(ctx, duration)
		}
		process := exec.CommandContext(ctx, command.Command, command.Args...)
		killedOnTimeout := false
		if command.Timeout != nil {
			kill := process.Cancel
			process.Cancel = func() error {
				err := kill()
				killedOnTimeout = err == nil
				return err
			}
		}
		process.Dir = command.Cwd
		process.Env = command.environment
		process.Stdin = stdin
		process.Stdout = stdout
		process.Stderr = stderr
		err := process.Run()
		cancel()
		// Run waits for the context watcher when the process has started.
		if command.Timeout != nil && (killedOnTimeout || errors.Is(err, context.DeadlineExceeded)) {
			return wrap(failure.Timeout, fmt.Errorf("timed out after %s", *command.Timeout))
		}
		if err != nil {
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
