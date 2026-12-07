package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"runtime/debug"

	"github.com/okutils/okenv/internal/constants"
	"github.com/okutils/okenv/internal/failure"
	"github.com/okutils/okenv/internal/parser"
	"github.com/okutils/okenv/internal/runner"
)

func main() {
	operationError := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if operationError == nil {
		return
	}
	code := 125
	var executionFailure *failure.Error
	if errors.As(operationError, &executionFailure) {
		switch executionFailure.Kind {
		case failure.Timeout:
			code = 124
		case failure.Start:
			code = 126
			if errors.Is(operationError, exec.ErrNotFound) {
				code = 127
			}
		case failure.Exit:
			var exitError *exec.ExitError
			if errors.As(operationError, &exitError) {
				code = exitError.ExitCode()
				if code < 0 {
					code = 1
				}
			}
		}
	}
	_, _ = fmt.Fprintf(os.Stderr, "okenv: %v\n", operationError)
	os.Exit(code)
}

type cliOptions struct {
	config, name, format                           string
	isList, isDryRun, isVerbose, isHelp, isVersion bool
}

func newFlagSet(options *cliOptions) *flag.FlagSet {
	flagSet := flag.NewFlagSet("okenv", flag.ContinueOnError)
	flagSet.SetOutput(io.Discard)
	flagSet.StringVar(&options.config, "config", constants.ConfigName, "JSON configuration path")
	flagSet.StringVar(&options.name, "run", constants.DefaultScript, "exact script name")
	flagSet.StringVar(&options.format, "format", "text", "list or preview format: text|json")
	flagSet.BoolVar(&options.isList, "list", false, "list scripts")
	flagSet.BoolVar(&options.isList, "l", false, "alias for --list")
	flagSet.BoolVar(&options.isDryRun, "dry-run", false, "preview without executing commands")
	flagSet.BoolVar(
		&options.isVerbose,
		"verbose",
		false,
		"show execution details on stderr (may expose sensitive values)",
	)
	flagSet.BoolVar(&options.isHelp, "help", false, "show help")
	flagSet.BoolVar(&options.isHelp, "h", false, "alias for --help")
	flagSet.BoolVar(&options.isVersion, "version", false, "show version")
	return flagSet
}

func run(arguments []string, stdin io.Reader, stdout, stderr io.Writer) error {
	var options cliOptions
	flagSet := newFlagSet(&options)
	usage := func() []byte {
		var buffer bytes.Buffer
		buffer.WriteString("Usage: okenv [options] [-- args...]\n\nOptions:\n")
		flagSet.SetOutput(&buffer)
		flagSet.PrintDefaults()
		flagSet.SetOutput(io.Discard)
		longOption := regexp.MustCompile(`(?m)^  -([^[:space:]]{2,})`)
		return longOption.ReplaceAll(buffer.Bytes(), []byte("  --$1"))
	}
	argumentError := func(operationError error) error { return fmt.Errorf("%w\n%s", operationError, usage()) }
	if operationError := flagSet.Parse(arguments); operationError != nil {
		return argumentError(operationError)
	}
	// A trailing consumed "--" can also be the value of a string option.
	var passthrough []string
	i := len(arguments) - flagSet.NArg()
	if i > 0 && arguments[i-1] == "--" {
		prefix := newFlagSet(&cliOptions{})
		if prefix.Parse(arguments[:i-1]) == nil && prefix.NArg() == 0 {
			passthrough = arguments[i:]
		}
	}
	if passthrough != nil && (options.isList || options.isHelp || options.isVersion) {
		return argumentError(fmt.Errorf("argument passthrough conflicts with list, help and version"))
	}
	if passthrough == nil && flagSet.NArg() > 0 {
		return argumentError(fmt.Errorf("unexpected positional arguments: %q", flagSet.Args()))
	}
	specifiedOptions := map[string]bool{}
	flagSet.Visit(func(option *flag.Flag) { specifiedOptions[option.Name] = true })
	if options.isList && (specifiedOptions["run"] || options.isDryRun || options.isVerbose) ||
		options.isDryRun && options.isVerbose {
		return argumentError(fmt.Errorf("conflicting operation options"))
	}
	if (options.isHelp || options.isVersion) &&
		(options.isHelp && options.isVersion || options.isList || options.isDryRun || options.isVerbose || specifiedOptions["run"] || specifiedOptions["config"] || specifiedOptions["format"]) {
		return argumentError(fmt.Errorf("help and version must be used independently"))
	}
	if options.format != "text" && options.format != "json" {
		return argumentError(fmt.Errorf("unsupported format %q", options.format))
	}
	if specifiedOptions["format"] && !options.isList && !options.isDryRun {
		return argumentError(fmt.Errorf("--format requires --list or --dry-run"))
	}
	if options.isHelp {
		buffer := []byte("okenv runs named scripts with JSON environment configuration.\n\n")
		buffer = append(buffer, usage()...)
		buffer = append(
			buffer,
			[]byte(
				"\nWithout --config, only ./config.okenv.json is opened; no parent search or fallback.\nWithout --run, the exact script name default is selected.\n--list conflicts with --run, --dry-run and --verbose.\n--verbose conflicts with --dry-run, writes text to stderr, and may expose sensitive values.\n--format applies only to lists and previews. Help and version must stand alone.\nBoolean options default to false. Use -- to append arguments to a single-command script.\n\nExamples:\n  okenv --run dev\n  okenv --run test -- -v\n  okenv --config config.okenv.production.json --run build\n  okenv --list\n  okenv --run dev --dry-run --format json\n  okenv --run dev --verbose\n",
			)...)
		return write(stdout, buffer)
	}
	if options.isVersion {
		versionValue := "unknown"
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
			versionValue = info.Main.Version
		}
		return write(
			stdout,
			fmt.Appendf(nil, "okenv %s (%s, %s/%s)\n", versionValue, runtime.Version(), runtime.GOOS, runtime.GOARCH),
		)
	}
	configuration, operationError := parser.Load(options.config)
	if operationError != nil {
		return operationError
	}
	if options.isList {
		body, operationError := listBody(configuration, runtime.GOOS, runtime.GOARCH, options.format)
		if operationError != nil {
			return operationError
		}
		return write(stdout, body)
	}
	executionPlan, operationError := runner.Build(
		configuration,
		options.config,
		options.name,
		runtime.GOOS,
		runtime.GOARCH,
		passthrough,
	)
	if operationError != nil {
		return operationError
	}
	if options.isDryRun {
		body, operationError := planBody(executionPlan, options.format)
		if operationError != nil {
			return operationError
		}
		if operationError = write(
			stderr,
			[]byte(Warning+"Preview only. No commands will be executed.\n"),
		); operationError != nil {
			return operationError
		}
		return write(stdout, body)
	}
	hooks := runner.Hooks{Ignored: func(index int, operationError error) error {
		return write(
			stderr,
			fmt.Appendf(
				nil,
				"okenv: script %q, command %d: ignored failure: %v\n",
				executionPlan.Script,
				index+1,
				operationError,
			),
		)
	}}

	if options.isVerbose {
		if operationError := write(
			stderr,
			[]byte(Warning+"Each command will be attempted after its details are printed.\n"),
		); operationError != nil {
			return operationError
		}
		if operationError := write(stderr, commonBody(executionPlan)); operationError != nil {
			return operationError
		}
		hooks.Before = func(index int) error { return write(stderr, commandBody(executionPlan, index)) }
	}
	return runner.Execute(executionPlan, stdin, stdout, stderr, hooks)
}
