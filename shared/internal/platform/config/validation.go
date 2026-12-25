package config

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/url"
)

// minServiceKey is the shortest accepted HMAC service key in bytes.
const minServiceKey = 32

func decodeKey(raw string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(raw)
}

func keys(named map[string]string) error {
	for name, key := range named {
		if len(key) < minServiceKey {
			return fmt.Errorf("%s must be at least %d bytes", name, minServiceKey)
		}
	}
	return nil
}

func absoluteURL(name, raw string, optional bool) error {
	if raw == "" && optional {
		return nil
	}
	if u, err := url.Parse(raw); err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%s %q is not an absolute URL", name, raw)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
