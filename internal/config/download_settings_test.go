package config

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestDownloadSettingsPrecedence(t *testing.T) {
	const file = "media_download_enabled = true\nmedia_retention_days = 3\n"
	env := []string{EnvPrefix + "MEDIA_DOWNLOAD_ENABLED=false", EnvPrefix + "MEDIA_RETENTION_DAYS=42"}
	flags := map[string]string{"media-download-enabled": "true", "media-retention-days": "36500"}
	for _, tt := range []struct {
		name, file string
		flags      map[string]string
		env        []string
		enabled    bool
		days       int
		source     Source
	}{
		{"default", "", nil, nil, false, 0, Default},
		{"file", file, nil, nil, true, 3, File},
		{"environment", file, nil, env, false, 42, Env},
		{"flags", file, flags, env, true, 36500, Flag},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t, tt.file)
			cfg, warnings := mustLoad(t, fx, tt.flags, tt.env...)
			if len(warnings) != 0 || cfg.MediaDownloadEnabled != tt.enabled || cfg.MediaRetentionDays != tt.days {
				t.Fatalf("enabled=%t days=%d warnings=%v", cfg.MediaDownloadEnabled, cfg.MediaRetentionDays, warnings)
			}
			for _, key := range []string{"media_download_enabled", "media_retention_days"} {
				if got := cfg.Origin(key).Source; got != tt.source {
					t.Errorf("%s: source %v, want %v", key, got, tt.source)
				}
			}
			if tt.file == "" {
				if _, err := os.Stat(fx.dataDir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Load created data directory: %v", err)
				}
			} else if entries, err := os.ReadDir(fx.dataDir); err != nil || len(entries) != 1 || entries[0].Name() != FileName {
				t.Errorf("unexpected writes during Load: %v, %v", entries, err)
			}
		})
	}
}

func TestDownloadSettingsInvalid(t *testing.T) {
	for _, tt := range []struct {
		setting, value  string
		flag, env, toml bool
	}{
		{"media_download_enabled", `"true"`, false, false, true},
		{"media_download_enabled", "1", true, true, true},
		{"media_download_enabled", "TRUE", true, true, false},
		{"media_retention_days", `"1"`, false, false, true},
		{"media_retention_days", "true", true, true, true},
		{"media_retention_days", "36501", true, true, true},
		{"media_retention_days", "-1", true, true, true},
		{"media_retention_days", "1.5", true, true, true},
		{"media_retention_days", "+1", true, true, false},
		{"media_retention_days", "0x10", true, true, false},
		{"media_retention_days", "999999999999999999999999999999", true, true, false},
	} {
		t.Run(tt.setting+"/"+tt.value, func(t *testing.T) {
			check := func(cfg *Config, _ []Warning, err error) {
				t.Helper()
				if cfg != nil || err == nil || !strings.Contains(err.Error(), tt.setting) {
					t.Errorf("Load: want failure naming %s, got %v", tt.setting, err)
				}
			}
			fx := newFixture(t, "")
			if tt.flag {
				check(fx.load(map[string]string{strings.ReplaceAll(tt.setting, "_", "-"): tt.value}))
			}
			if tt.env {
				check(fx.load(nil, EnvPrefix+strings.ToUpper(tt.setting)+"="+tt.value))
			}
			if tt.toml {
				check(newFixture(t, tt.setting+" = "+tt.value+"\n").load(nil))
			}
		})
	}
}
