package config

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

const defaultListen = "127.0.0.1:8000"

var (
	errListen  = errors.New("must be host:port with a loopback host (127.x.y.z, [::1] or localhost) and a port from 1 to 65535")
	errConnect = errors.New("must be http://host[:port]/mcp with a loopback host (127.x.y.z, [::1] or localhost) " +
		"and no user name, query or fragment")
)

func listenSetting() Setting {
	return Setting{
		Name:      "listen",
		Flag:      "listen",
		FileKey:   "listen",
		Default:   func(Inputs) (string, error) { return defaultListen, nil },
		Usage:     "Loopback address serve listens on",
		ParseText: parseListen,
		ParseTOML: tomlString(parseListen),
		Apply:     func(c *Config, v any) { c.Listen = v.(string) },
		Text:      func(c *Config) string { return c.Listen },
	}
}

// connectSetting is not allowed in config.toml, so that a file shared with serve cannot turn every stdio start
// into a relay.
func connectSetting() Setting {
	return Setting{
		Name:        "connect",
		Flag:        "connect",
		Default:     func(Inputs) (string, error) { return "", nil },
		DefaultFrom: func(*Config) any { return "" },
		Usage:       "URL of a running serve for stdio to relay to",
		// A refused URL may carry a password, which the message must not repeat.
		Redacted:  true,
		ParseText: parseConnect,
		Apply:     func(c *Config, v any) { c.Connect = v.(string) },
		Text:      func(c *Config) string { return c.Connect },
	}
}

// loopbackHost accepts a literal loopback address or localhost, which is never resolved. bracketed says how
// the host was written, so that only an IPv6 address may be in brackets.
func loopbackHost(host string, bracketed bool) bool {
	if strings.EqualFold(host, "localhost") {
		return !bracketed
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.Zone() != "" || addr.Is4In6() {
		return false
	}
	return addr.IsLoopback() && addr.Is6() == bracketed
}

func validPort(port string) (uint64, bool) {
	n, err := strconv.ParseUint(port, 10, 16)
	return n, err == nil && n > 0
}

// parseListen returns the address to bind, with localhost replaced by 127.0.0.1.
func parseListen(s string) (any, error) {
	host, port, err := net.SplitHostPort(s)
	if err != nil || !loopbackHost(host, strings.HasPrefix(s, "[")) {
		return nil, errListen
	}
	n, ok := validPort(port)
	if !ok {
		return nil, errListen
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.FormatUint(n, 10)), nil
}

func parseConnect(s string) (any, error) {
	u, err := url.Parse(s)
	// The parser drops an empty query or fragment, so their marks are looked for in the text.
	if err != nil || u.Scheme != "http" || u.Opaque != "" || u.User != nil || strings.ContainsAny(s, "?#") ||
		u.Path != "/mcp" || u.RawPath != "" || strings.HasSuffix(u.Host, ":") ||
		!loopbackHost(u.Hostname(), strings.HasPrefix(u.Host, "[")) {
		return nil, errConnect
	}
	if port := u.Port(); port != "" {
		if _, ok := validPort(port); !ok {
			return nil, errConnect
		}
	}
	return s, nil
}
