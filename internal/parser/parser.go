package parser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"
)

var _ json.Unmarshaler = (*Command)(nil)

func Load(path string) (*Config, error) {
	configFile, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%q: open config: %w", path, err)
	}
	data, err := io.ReadAll(configFile)
	_ = configFile.Close()
	if err != nil {
		return nil, fmt.Errorf("%q: read config: %w", path, err)
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var config Config
	if err = json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("%q: decode config: %w", path, err)
	}
	if err = config.Validate(); err != nil {
		return nil, fmt.Errorf("%q: validate config: %w", path, err)
	}
	return &config, nil
}

func (config *Config) Validate() error {
	if err := validateOptions(config.Options, "options"); err != nil {
		return err
	}
	if err := validateEnv(config.Env, "env"); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(config.Scripts)) {
		script := config.Scripts[name]
		fieldPath := MapPath("scripts", name)
		if !script.HasExecution() && len(script.Overrides) > 0 &&
			(script.Cwd != nil || script.Env != nil || script.Args != nil || script.IgnoreError != nil || script.Options.CheckEnv != nil) {
			return fmt.Errorf("%s: default execution fields have no default branch", fieldPath)
		}
		if err := validateBranch(&script.Branch, fieldPath); err != nil {
			return err
		}
		seen := map[string]bool{}
		for index := range script.Overrides {
			override := &script.Overrides[index]
			overridePath := fmt.Sprintf("%s.overrides[%d]", fieldPath, index)
			if err := override.Validate(seen); err != nil {
				return fmt.Errorf("%s: %w", overridePath, err)
			}
			if err := validateBranch(&override.Branch, overridePath); err != nil {
				return err
			}
		}
		config.Scripts[name] = script
	}
	return nil
}

func (command *Command) UnmarshalJSON(data []byte) error {
	type plainCommand Command
	decoded := struct {
		*plainCommand

		Options Options         `json:"options"`
		Cwd     json.RawMessage `json:"cwd"`
	}{plainCommand: (*plainCommand)(command)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Options.CheckEnv != nil {
		return fmt.Errorf("commands entries do not support options.checkEnv")
	}
	// Defer a cwd type error so validation can report the command index.
	if decoded.Cwd != nil {
		command.cwdError = json.Unmarshal(decoded.Cwd, &command.Cwd)
	}
	return nil
}

func validateBranch(branch *Branch, fieldPath string) error {
	if branch.Command != nil && branch.Commands != nil {
		return fmt.Errorf("%s: command and commands are mutually exclusive", fieldPath)
	}
	if branch.Command == nil && (branch.Args != nil || branch.IgnoreError != nil) {
		return fmt.Errorf("%s: args and ignoreError require a single command", fieldPath)
	}
	if branch.Command == nil && branch.Timeout != nil {
		return fmt.Errorf("%s.timeout: timeout requires a single command", fieldPath)
	}
	var err error
	branch.TimeoutDuration, err = parseTimeout(branch.Timeout)
	if err != nil {
		return fmt.Errorf("%s.timeout: %w", fieldPath, err)
	}
	for index := range branch.Commands {
		command := &branch.Commands[index]
		if command.cwdError != nil {
			return fmt.Errorf("%s.commands[%d].cwd: %w", fieldPath, index, command.cwdError)
		}
		command.TimeoutDuration, err = parseTimeout(command.Timeout)
		if err != nil {
			return fmt.Errorf("%s.commands[%d].timeout: %w", fieldPath, index, err)
		}
	}
	if err := validateOptions(branch.Options, fieldPath+".options"); err != nil {
		return err
	}
	return validateEnv(branch.Env, fieldPath+".env")
}

func parseTimeout(timeout *string) (time.Duration, error) {
	if timeout == nil {
		return 0, nil
	}
	return time.ParseDuration(*timeout)
}

func validateEnv(environment map[string]EnvDefinition, path string) error {
	for _, name := range slices.Sorted(maps.Keys(environment)) {
		definition := environment[name]
		fieldPath := MapPath(path, name)
		if name == "" || strings.Contains(name, "=") {
			return fmt.Errorf("%s: environment name must be nonempty and must not contain '='", fieldPath)
		}
		if strings.ContainsRune(name, 0) {
			return fmt.Errorf("%s: environment name contains NUL", fieldPath)
		}
		if definition.Value == nil && len(definition.Overrides) == 0 {
			return fmt.Errorf("%s: environment definition has no value source", fieldPath)
		}
		seen := map[string]bool{}
		for index, override := range definition.Overrides {
			overridePath := fmt.Sprintf("%s.overrides[%d]", fieldPath, index)
			if err := override.Validate(seen); err != nil {
				return fmt.Errorf("%s: %w", overridePath, err)
			}
			if override.Value == nil {
				return fmt.Errorf("%s.value: value is required", overridePath)
			}
		}
	}
	return nil
}

func MapPath(base, entryName string) string { return base + "[" + strconv.Quote(entryName) + "]" }

func validateOptions(options Options, path string) error {
	for _, name := range slices.Sorted(maps.Keys(options.CheckEnv)) {
		rule := options.CheckEnv[name]
		rulePath := MapPath(path+".checkEnv", name)
		if rule.IsRequired && rule.Enum != nil && len(rule.Enum) == 0 {
			return fmt.Errorf("%s: required cannot be combined with an empty enum", rulePath)
		}
		rule.CompiledPattern = nil
		if rule.Pattern != nil {
			// Parse independently so grouping cannot repair invalid expressions,
			// and normalize quoted literals before adding full-value boundaries.
			expression, err := syntax.Parse(*rule.Pattern, syntax.Perl)
			if err != nil {
				return fmt.Errorf("%s.pattern: %w", rulePath, err)
			}
			compiled, err := regexp.Compile(`\A(?:` + expression.String() + `)\z`)
			if err != nil {
				return fmt.Errorf("%s.pattern: %w", rulePath, err)
			}
			rule.CompiledPattern = compiled
		}
		options.CheckEnv[name] = rule
	}
	return nil
}
