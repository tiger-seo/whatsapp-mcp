package config

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// EnvPrefix starts the name of every environment variable that whatsapp-mcp reads.
const EnvPrefix = "WHATSAPP_MCP_"

// Setting describes one configuration value. Flags, help, the environment lookup, the config.toml checks
// and the debug dump are all generated from these descriptors, so a new setting is one descriptor plus
// one Config field.
type Setting struct {
	// Name is the canonical snake_case name, used in messages and the debug dump.
	Name string
	// Flag is the command-line flag without dashes.
	Flag string
	// Env is the environment variable, always EnvPrefix + upper-case Name.
	Env string
	// FileKey is the key in config.toml; empty means the setting is not allowed in the file.
	FileKey string
	// Default returns the default value as text.
	Default func(in Inputs) (string, error)
	// Usage is the one-line description shown in help.
	Usage string
	// Secret keeps the value out of logs and output.
	Secret bool
	// Redacted keeps the value out of error messages and shows only Text's summary in the debug dump.
	Redacted bool
	// DefaultFrom, when set, builds the default from the settings resolved before this one, instead of parsing
	// the text Default returns, which is then only shown in help.
	DefaultFrom func(*Config) any
	// ParseText parses and validates a flag, environment or default value.
	ParseText func(string) (any, error)
	// ParseTOML checks the TOML type of a config.toml value, then validates it as ParseText does.
	ParseTOML func(any) (any, error)
	// Apply stores a parsed value in the Config.
	Apply func(*Config, any)
	// Text renders the effective value for the debug dump.
	Text func(*Config) string
}

// Settings returns the registry, in the order used by help and the debug dump. The data directory comes
// first because config.toml is found through it.
func Settings() []Setting {
	settings := registry()
	for i := range settings {
		settings[i].Env = EnvPrefix + strings.ToUpper(settings[i].Name)
	}
	return settings
}

// registry returns the descriptors without their environment variables. Tests replace it to add settings.
var registry = func() []Setting {
	return []Setting{
		{
			Name:      "data_dir",
			Flag:      "data-dir",
			Default:   defaultDataDir,
			Usage:     "Data directory",
			ParseText: parseAbsPath,
			Apply:     func(c *Config, v any) { c.DataDir = v.(string) },
			Text:      func(c *Config) string { return c.DataDir },
		},
		{
			Name:      "log_level",
			Flag:      "log-level",
			FileKey:   "log_level",
			Default:   func(Inputs) (string, error) { return "info", nil },
			Usage:     "Log level: debug, info, warn, error",
			ParseText: parseLogLevel,
			ParseTOML: tomlString(parseLogLevel),
			Apply:     func(c *Config, v any) { c.LogLevel = v.(slog.Level) },
			Text:      func(c *Config) string { return strings.ToLower(c.LogLevel.String()) },
		},
		sendAllowedDirsSetting(),
		sendAllowedRecipientsSetting(),
		ffmpegSetting(),
		{
			Name:    "media_download_enabled",
			Flag:    "media-download-enabled",
			FileKey: "media_download_enabled",
			Default: func(Inputs) (string, error) { return "false", nil },
			Usage:   "Allow attachment downloads in stdio and serve (true or false)",
			ParseText: func(s string) (any, error) {
				switch s {
				case "true":
					return true, nil
				case "false":
					return false, nil
				default:
					return nil, errors.New("must be true or false")
				}
			},
			ParseTOML: func(v any) (any, error) {
				if b, ok := v.(bool); ok {
					return b, nil
				}
				return nil, &TypeError{Want: "a boolean", Got: v}
			},
			Apply: func(c *Config, v any) { c.MediaDownloadEnabled = v.(bool) },
			Text:  func(c *Config) string { return strconv.FormatBool(c.MediaDownloadEnabled) },
		},
		{
			Name:    "media_retention_days",
			Flag:    "media-retention-days",
			FileKey: "media_retention_days",
			Default: func(Inputs) (string, error) { return "0", nil },
			Usage:   "Days to retain downloaded media, 0 disables age cleanup (0 to 36500)",
			ParseText: func(s string) (any, error) {
				n, err := strconv.ParseUint(s, 10, 16)
				if err != nil {
					return nil, errMediaRetentionDays
				}
				return mediaRetentionDays(int64(n))
			},
			ParseTOML: func(v any) (any, error) {
				if n, ok := v.(int64); ok {
					return mediaRetentionDays(n)
				}
				return nil, &TypeError{Want: "an integer", Got: v}
			},
			Apply: func(c *Config, v any) { c.MediaRetentionDays = v.(int) },
			Text:  func(c *Config) string { return strconv.Itoa(c.MediaRetentionDays) },
		},
		listenSetting(),
		connectSetting(),
	}
}

var errMediaRetentionDays = errors.New("must be a whole decimal number from 0 through 36500")

func mediaRetentionDays(n int64) (any, error) {
	if n < 0 || n > 36500 {
		return nil, errMediaRetentionDays
	}
	return int(n), nil
}

// DefaultHelp returns the default as help shows it. A secret's default is not shown.
func (s Setting) DefaultHelp(in Inputs) (string, error) {
	if s.Secret {
		return secretText, nil
	}
	return s.Default(in)
}

func parseLogLevel(s string) (any, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return nil, errors.New("is not valid; use debug, info, warn or error")
}

func parseAbsPath(s string) (any, error) {
	if !filepath.IsAbs(s) {
		return nil, errors.New("is not an absolute path")
	}
	return filepath.Clean(s), nil
}

// TypeError reports a config.toml value of the wrong TOML type.
type TypeError struct {
	Want string // with its article, e.g. "a string"
	Got  any
}

func (e *TypeError) Error() string {
	return fmt.Sprintf("must be %s, not %s", e.Want, tomlTypeName(e.Got))
}

// tomlString accepts only TOML strings and passes them to parse.
func tomlString(parse func(string) (any, error)) func(any) (any, error) {
	return func(v any) (any, error) {
		s, ok := v.(string)
		if !ok {
			return nil, &TypeError{Want: "a string", Got: v}
		}
		return parse(s)
	}
}

// tomlTypeName names the TOML type of a value decoded by go-toml into an any, with its article.
func tomlTypeName(v any) string {
	switch v.(type) {
	case string:
		return "a string"
	case int64:
		return "an integer"
	case float64:
		return "a float"
	case bool:
		return "a boolean"
	case time.Time:
		return "a datetime"
	case []any:
		return "an array"
	case map[string]any:
		return "a table"
	}
	// go-toml's LocalDate, LocalTime and LocalDateTime.
	if strings.HasPrefix(fmt.Sprintf("%T", v), "toml.Local") {
		return "a datetime"
	}
	return fmt.Sprintf("a %T", v)
}
