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
	IgnoredHook func(index int, operationError error) error
	Hooks       struct {
		Before  BeforeHook
		Ignored IgnoredHook
	}
)

func Execute(executionPlan *Plan, stdin io.Reader, stdout, stderr io.Writer, hooks Hooks) error {
	for index, command := range executionPlan.Commands {
		wrap := func(kind failure.Kind, operationError error) error {
			return &failure.Error{Kind: kind, Script: executionPlan.Script, Command: index + 1, Err: operationError}
		}
		if hooks.Before != nil {
			if operationError := hooks.Before(index); operationError != nil {
				return wrap(failure.Own, operationError)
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
		operationError := process.Run()
		cancel()
		// Run waits for the context watcher when the process has started.
		if command.Timeout != nil && (killedOnTimeout || errors.Is(operationError, context.DeadlineExceeded)) {
			return wrap(failure.Timeout, fmt.Errorf("timed out after %s", *command.Timeout))
		}
		if operationError != nil {
			var exit *exec.ExitError
			if !errors.As(operationError, &exit) {
				return wrap(failure.Start, operationError)
			}
			if exit.ExitCode() < 0 || !command.IgnoreError {
				return wrap(failure.Exit, operationError)
			}
			if hooks.Ignored != nil {
				if hookError := hooks.Ignored(index, operationError); hookError != nil {
					return wrap(failure.Own, hookError)
				}
			}
		}
	}
	return nil
}
