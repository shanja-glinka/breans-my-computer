package config

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// SharedConnected reports whether this host is a shared worker on another machine, which talks
// to the Orchestrator over its public URL and proves itself with its enrolled machine key.
func (c HostWorkerConfig) SharedConnected() bool { return c.SharedKeyRoot != "" }

// ValidateShared checks the "shared connected worker" mode (IMPL-059 B6a) before any key store is
// opened. The mode excludes every shared secret of the server worker: the machine key replaces
// HOST_ORCH_KEY, and attachments come through the Orchestrator instead of Core's fetch key. The
// sealing key of the machine key is required, because the key is the only credential of the worker.
func (c HostWorkerConfig) ValidateShared() error {
	if c.SharedKeyRoot == "" {
		if len(c.SharedProviders) > 0 {
			return errors.New("HOST_SHARED_PROVIDERS requires HOST_SHARED_KEY_ROOT")
		}
		return nil
	}
	if c.PersonalKeyRoot != "" {
		return errors.New("HOST_SHARED_KEY_ROOT and HOST_PERSONAL_KEY_ROOT select different modes")
	}
	if !filepath.IsAbs(c.SharedKeyRoot) || filepath.Clean(c.SharedKeyRoot) != c.SharedKeyRoot || !personalHostID.MatchString(c.HostID) {
		return errors.New("shared connected worker requires exact absolute key root and bounded host ID")
	}
	if c.OrchKey != "" || c.AttachmentFetchKey != "" {
		return errors.New("shared connected worker must not receive HOST_ORCH_KEY or HOST_ATTACHMENT_FETCH_KEY")
	}
	for i, p := range c.SharedProviders {
		if !slices.Contains(wire.RuntimeExecutors(), p) || slices.Contains(c.SharedProviders[:i], p) {
			return fmt.Errorf("HOST_SHARED_PROVIDERS %q must list known providers at most once each", strings.Join(c.SharedProviders, ","))
		}
	}
	if _, err := publicBaseURL("HOST_ORCH_URL", c.OrchURL); err != nil {
		return err
	}
	if _, err := c.VaultKeys(); err != nil {
		return err
	}
	return nil
}

// publicBaseURL checks a base address that other machines reach over the network: https (plain
// http only for a loopback host, for local stacks and tests), a host, no credentials, no query or
// fragment and no path. It returns the address without a trailing slash.
func publicBaseURL(name, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("%s must be a scheme and host without path, credentials or query", name)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return "", fmt.Errorf("%s must be an https URL", name)
	}
	return u.Scheme + "://" + u.Host, nil
}
