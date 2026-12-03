package runner

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/okutils/okenv/internal/parser"
)

type Context struct {
	Config string `json:"config"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Branch string `json:"branch"`
}
type Plan struct {
	Context  Context          `json:"context"`
	Script   string           `json:"script"`
	Cwd      string           `json:"cwd"`
	Env      []string         `json:"env"`
	Commands []PlannedCommand `json:"commands"`
}

type PlannedCommand struct {
	environment []string
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Cwd         string   `json:"cwd"`
	IgnoreError bool     `json:"ignoreError"`
	Timeout     *string  `json:"timeout,omitempty"`
}

func IsAvailable(script parser.Script, operatingSystem, architecture string) bool {
	_, isAvailable := matchBranch(script, operatingSystem, architecture)
	return isAvailable
}

func matchBranch(script parser.Script, operatingSystem, architecture string) (int, bool) {
	for index := range script.Overrides {
		if script.Overrides[index].IsMatch(operatingSystem, architecture) {
			return index, true
		}
	}
	return -1, script.HasExecution() || len(script.Overrides) == 0
}

func Build(config *parser.Config, input, name, operatingSystem, architecture string) (*Plan, error) {
	executionPlan, operationError := build(config, input, name, operatingSystem, architecture)
	if operationError != nil {
		return nil, fmt.Errorf("%q: %w", input, operationError)
	}
	return executionPlan, nil
}
func build(config *parser.Config, input, name, operatingSystem, architecture string) (*Plan, error) {
	script, ok := config.Scripts[name]
	if !ok {
		return nil, fmt.Errorf("script %q does not exist", name)
	}
	index, isAvailable := matchBranch(script, operatingSystem, architecture)
	if !isAvailable {
		return nil, fmt.Errorf("script %q is unavailable on %s/%s", name, operatingSystem, architecture)
	}
	path := parser.MapPath("scripts", name)
	selectedBranch := &script.Branch
	branch := "default"
	if index >= 0 {
		selectedBranch = &script.Overrides[index].Branch
		path += fmt.Sprintf(".overrides[%d]", index)
		branch = "override"
	}
	absolutePath, operationError := filepath.Abs(input)
	if operationError != nil {
		return nil, fmt.Errorf("resolve config path: %w", operationError)
	}
	executionPlan := &Plan{
		Context:  Context{Config: absolutePath, OS: operatingSystem, Arch: architecture, Branch: branch},
		Script:   name,
		Env:      []string{},
		Commands: []PlannedCommand{},
	}
	commands := selectedBranch.Commands
	isSingle := selectedBranch.Command != nil
	if isSingle {
		shouldIgnore := false
		if selectedBranch.IgnoreError != nil {
			shouldIgnore = *selectedBranch.IgnoreError
		}
		commands = []parser.Command{
			{
				Command:     *selectedBranch.Command,
				Args:        selectedBranch.Args,
				IgnoreError: shouldIgnore,
				Timeout:     selectedBranch.Timeout,
			},
		}
	}
	shouldCheckNUL := operatingSystem == "windows" || operatingSystem == "linux" || operatingSystem == "darwin" ||
		operatingSystem == "freebsd"
	check := func(value, path, what string) error {
		if shouldCheckNUL && strings.ContainsRune(value, 0) {
			return fmt.Errorf("%s: %s contains NUL after environment expansion", path, what)
		}
		return nil
	}
	checkExecution := func(value, path, what string) error {
		if len(commands) == 0 {
			return nil
		}
		return check(value, path, what)
	}
	for _, layer := range []struct {
		environment map[string]parser.EnvDefinition
		path        string
	}{{environment: config.Env, path: "env"}, {environment: selectedBranch.Env, path: path + ".env"}} {
		for _, entryName := range slices.Sorted(maps.Keys(layer.environment)) {
			definition := layer.environment[entryName]
			value := definition.Value
			environmentPath := parser.MapPath(layer.path, entryName)
			valuePath := environmentPath + ".value"
			for index, override := range definition.Overrides {
				if override.IsMatch(operatingSystem, architecture) {
					value = override.Value
					valuePath = fmt.Sprintf("%s.overrides[%d].value", environmentPath, index)
					break
				}
			}
			if value == nil {
				continue
			}
			expanded := os.ExpandEnv(*value)
			if operationError := check(entryName, environmentPath, "environment name"); operationError != nil {
				return nil, operationError
			}
			if operationError := check(expanded, valuePath, "environment value"); operationError != nil {
				return nil, operationError
			}
			executionPlan.Env = append(executionPlan.Env, entryName+"="+expanded)
		}
	}
	configDir := filepath.Dir(absolutePath)
	resolveCwd := func(value *string, fallback, fieldPath string) (string, error) {
		cwd := fallback
		if value != nil {
			cwd = os.ExpandEnv(*value)
			if err := checkExecution(cwd, fieldPath, "working directory"); err != nil {
				return "", err
			}
			if cwd != "" && !filepath.IsAbs(cwd) {
				cwd = filepath.Join(configDir, cwd)
			}
		}
		return cwd, checkExecution(cwd, fieldPath, "working directory")
	}
	executionPlan.Cwd, operationError = resolveCwd(selectedBranch.Cwd, configDir, path+".cwd")
	if operationError != nil {
		return nil, operationError
	}
	for index, command := range commands {
		commandPath := path
		if !isSingle {
			commandPath += fmt.Sprintf(".commands[%d]", index)
		}
		cwd, err := resolveCwd(command.Cwd, executionPlan.Cwd, commandPath+".cwd")
		if err != nil {
			return nil, err
		}
		command.Command = os.ExpandEnv(command.Command)
		if command.Command == "" {
			return nil, fmt.Errorf("%s.command: command is empty after environment expansion", commandPath)
		}
		if operationError := checkExecution(command.Command, commandPath+".command", "command"); operationError != nil {
			return nil, operationError
		}
		arguments := make([]string, len(command.Args))
		for argumentIndex, argument := range command.Args {
			arguments[argumentIndex] = os.ExpandEnv(argument)
			if operationError := checkExecution(
				arguments[argumentIndex],
				fmt.Sprintf("%s.args[%d]", commandPath, argumentIndex),
				"argument",
			); operationError != nil {
				return nil, operationError
			}
		}
		var timeout *string
		if command.Timeout != nil {
			timeout = new(*command.Timeout)
		}
		executionPlan.Commands = append(executionPlan.Commands, PlannedCommand{
			Command:     command.Command,
			Args:        arguments,
			Cwd:         cwd,
			IgnoreError: command.IgnoreError,
			Timeout:     timeout,
		})
	}
	prepareEnvironment := func(cwd string) ([]string, error) {
		// Let os/exec prepare PWD before applying explicit configuration.
		process := &exec.Cmd{Dir: cwd}
		process.Env = append(process.Environ(), executionPlan.Env...)
		environment := process.Environ()
		for _, layer := range []struct {
			options parser.Options
			path    string
		}{
			{options: config.Options, path: "options"},
			{options: selectedBranch.Options, path: path + ".options"},
		} {
			if err := checkEnvironment(layer.options, layer.path, environment); err != nil {
				return nil, err
			}
		}
		return environment, nil
	}
	if len(executionPlan.Commands) == 0 {
		if _, err := prepareEnvironment(executionPlan.Cwd); err != nil {
			return nil, err
		}
	}
	for index := range executionPlan.Commands {
		command := &executionPlan.Commands[index]
		environment, err := prepareEnvironment(command.Cwd)
		if err != nil {
			if isSingle {
				return nil, err
			}
			return nil, fmt.Errorf("%s.commands[%d]: %w", path, index, err)
		}
		command.environment = environment
	}
	return executionPlan, nil
}

func checkEnvironment(options parser.Options, path string, environment []string) error {
	values := make(map[string]string, len(environment))
	normalize := func(name string) string {
		if runtime.GOOS == "windows" {
			return strings.ToLower(name)
		}
		return name
	}
	for _, entry := range environment {
		// os/exec permits Windows drive entries such as =C:=C:\work.
		separator := strings.IndexByte(entry, '=')
		if separator == 0 {
			separator = strings.IndexByte(entry[1:], '=') + 1
		}
		if separator > 0 {
			values[normalize(entry[:separator])] = entry[separator+1:]
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options.CheckEnv)) {
		rule := options.CheckEnv[name]
		rulePath := parser.MapPath(path+".checkEnv", name)
		value, ok := values[normalize(name)]
		if rule.IsRequired {
			if !ok {
				return fmt.Errorf("%s.required: environment variable is missing", rulePath)
			}
			if value == "" {
				return fmt.Errorf("%s.required: environment variable is empty", rulePath)
			}
		}
		if !ok {
			continue
		}
		if rule.Enum != nil && !slices.Contains(rule.Enum, value) {
			return fmt.Errorf("%s.enum: environment value is not in enum", rulePath)
		}
		if rule.CompiledPattern != nil && !rule.CompiledPattern.MatchString(value) {
			return fmt.Errorf("%s.pattern: environment value does not fully match pattern", rulePath)
		}
	}
	return nil
}
