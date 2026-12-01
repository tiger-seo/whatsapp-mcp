package downloadapi

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DirectPath validates the service-relative locator before it reaches the client.
func DirectPath(raw string) (*url.URL, error) {
	unsafe := func(s string) bool {
		return !utf8.ValidString(s) || strings.ContainsRune(s, '\\') || strings.ContainsFunc(s, unicode.IsControl)
	}
	if len(raw) == 0 || len(raw) > 4096 || raw[0] != '/' || strings.HasPrefix(raw, "//") || strings.ContainsRune(raw, '#') || unsafe(raw) {
		return nil, InvalidMediaInfo
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Host != "" || u.IsAbs() || unsafe(u.Path) {
		return nil, InvalidMediaInfo
	}
	for _, segment := range strings.Split(u.EscapedPath(), "/") {
		part, err := url.PathUnescape(segment)
		if err != nil || part == "." || part == ".." || strings.ContainsRune(part, '/') {
			return nil, InvalidMediaInfo
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, InvalidMediaInfo
	}
	for k, values := range query {
		switch strings.ToLower(k) {
		case "hash", "mms-type", "__wa-mms":
			return nil, InvalidMediaInfo
		}
		if unsafe(k) {
			return nil, InvalidMediaInfo
		}
		for _, v := range values {
			if unsafe(v) {
				return nil, InvalidMediaInfo
			}
		}
	}
	return u, nil
}
