package config

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestListenAndConnectPrecedence(t *testing.T) {
	const file = "listen = \"127.0.0.2:8100\"\n"
	env := []string{EnvPrefix + "LISTEN=[::1]:8200", EnvPrefix + "CONNECT=http://127.0.0.1:8200/mcp"}
	flags := map[string]string{"listen": "localhost:8300", "connect": "http://localhost:8300/mcp"}
	for _, tt := range []struct {
		name, file      string
		flags           map[string]string
		env             []string
		listen, connect string
		source          Source
		connectSource   Source
	}{
		{"default", "", nil, nil, "127.0.0.1:8000", "", Default, Default},
		{"file", file, nil, nil, "127.0.0.2:8100", "", File, Default},
		{"environment", file, nil, env, "[::1]:8200", "http://127.0.0.1:8200/mcp", Env, Env},
		{"flags", file, flags, env, "127.0.0.1:8300", "http://localhost:8300/mcp", Flag, Flag},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newFixture(t, tt.file)
			cfg, warnings := mustLoad(t, fx, tt.flags, tt.env...)
			if len(warnings) != 0 || cfg.Listen != tt.listen || cfg.Connect != tt.connect {
				t.Fatalf("listen=%q connect=%q warnings=%v", cfg.Listen, cfg.Connect, warnings)
			}
			if a, b := cfg.Origin("listen").Source, cfg.Origin("connect").Source; a != tt.source || b != tt.connectSource {
				t.Errorf("sources %v and %v, want %v and %v", a, b, tt.source, tt.connectSource)
			}
			if tt.file == "" {
				if _, err := os.Stat(fx.dataDir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Load created the data directory: %v", err)
				}
			}
		})
	}
}

func TestListenValues(t *testing.T) {
	for value, want := range map[string]string{
		"127.0.0.1:1":           "127.0.0.1:1",
		"127.255.255.254:65535": "127.255.255.254:65535",
		"[::1]:8000":            "[::1]:8000",
		"LocalHost:8000":        "127.0.0.1:8000",
	} {
		cfg, _ := mustLoad(t, newFixture(t, ""), map[string]string{"listen": value})
		if cfg.Listen != want {
			t.Errorf("%s: got %q, want %q", value, cfg.Listen, want)
		}
	}
	for _, value := range []string{
		"", "0.0.0.0:8000", "[::]:8000", "192.168.1.10:8000", "10.0.0.1:8000", "example.com:8000", "localhost.:8000",
		"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:-1", "127.0.0.1:http", "127.0.0.1:", "127.0.0.1", ":8000",
		"::1:8000", "[127.0.0.1]:8000", "[localhost]:8000", "[::ffff:127.0.0.1]:8000", "[::1%lo]:8000",
		"127.1:8000", "0127.0.0.1:8000", "http://127.0.0.1:8000", " 127.0.0.1:8000",
	} {
		fx := newFixture(t, "")
		cfg, _, err := fx.load(map[string]string{"listen": value})
		if cfg != nil || err == nil || !strings.Contains(err.Error(), "listen") {
			t.Errorf("%q: want a failure naming listen, got %v", value, err)
		}
	}
	for name, file := range map[string]string{"wrong type": "listen = 8000\n", "bad value": "listen = \"0.0.0.0:8000\"\n"} {
		if cfg, _, err := newFixture(t, file).load(nil); cfg != nil || err == nil {
			t.Errorf("%s: the file value was accepted", name)
		}
	}
}

func TestConnectValues(t *testing.T) {
	for _, value := range []string{
		"http://127.0.0.1:8000/mcp", "http://127.9.9.9/mcp", "http://[::1]:8000/mcp", "http://localhost/mcp",
		"http://localhost:65535/mcp",
	} {
		cfg, _ := mustLoad(t, newFixture(t, ""), map[string]string{"connect": value})
		if cfg.Connect != value {
			t.Errorf("%s: got %q", value, cfg.Connect)
		}
	}
	for _, value := range []string{
		"", "https://127.0.0.1:8000/mcp", "127.0.0.1:8000/mcp", "http://192.168.1.10:8000/mcp", "http://0.0.0.0/mcp",
		"http://[::]/mcp", "http://example.com/mcp", "http://user@127.0.0.1/mcp", "http://user:hunter2@127.0.0.1/mcp",
		"http://127.0.0.1/mcp?x=1", "http://127.0.0.1/mcp?", "http://127.0.0.1/mcp#x", "http://127.0.0.1/mcp#",
		"http://127.0.0.1/", "http://127.0.0.1/mcp/", "http://127.0.0.1/MCP", "http://127.0.0.1/%6Dcp",
		"http://127.0.0.1:0/mcp", "http://127.0.0.1:65536/mcp", "http://127.0.0.1:/mcp", "http://::1/mcp",
		"http://[127.0.0.1]/mcp", "http:127.0.0.1/mcp",
	} {
		fx := newFixture(t, "")
		cfg, _, err := fx.load(map[string]string{"connect": value})
		if cfg != nil || err == nil || !strings.Contains(err.Error(), "connect") {
			t.Errorf("%q: want a failure naming connect, got %v", value, err)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the message repeats the password: %v", err)
		}
	}
}

func TestConnectIsNotAllowedInTheFile(t *testing.T) {
	cfg, _, err := newFixture(t, "connect = \"http://127.0.0.1:8000/mcp\"\n").load(nil)
	if cfg != nil || err == nil || !strings.Contains(err.Error(), "--connect") {
		t.Errorf("want a refusal that names --connect, got %v", err)
	}
}
