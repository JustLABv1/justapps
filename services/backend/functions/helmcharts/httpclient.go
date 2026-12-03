package helmcharts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"justapps-backend/pkg/models"

	"github.com/uptrace/bun"
	"golang.org/x/net/http/httpproxy"
)

const upstreamTimeout = 2 * time.Minute

// LoadSettings returns the Helm settings, with defaults when none are stored.
func LoadSettings(ctx context.Context, db bun.IDB) (models.HelmSettings, error) {
	settings := DefaultSettings()
	err := db.NewSelect().Model(&settings).Where("id = 'default'").Scan(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(), err
	}
	return settings, nil
}

func DefaultSettings() models.HelmSettings {
	return models.HelmSettings{
		ID:                     "default",
		Enabled:                true,
		MaxUploadMB:            10,
		UpstreamRefreshMinutes: 360,
	}
}

// ProxyConfigured reports whether upstream traffic would go through a proxy,
// either from the settings or from the process environment.
func ProxyConfigured(settings models.HelmSettings) bool {
	if strings.TrimSpace(settings.HTTPProxy) != "" || strings.TrimSpace(settings.HTTPSProxy) != "" {
		return true
	}
	env := httpproxy.FromEnvironment()
	return env.HTTPProxy != "" || env.HTTPSProxy != ""
}

// NewUpstreamClient returns the HTTP client used for all upstream chart
// traffic. With useProxy it routes requests through the configured proxy (or
// the HTTP_PROXY/HTTPS_PROXY environment variables when none is configured).
// Unless the admin allows private networks, it refuses targets that resolve
// to private, loopback or link-local addresses. Loopback and link-local
// (including cloud metadata endpoints) are always refused.
func NewUpstreamClient(settings models.HelmSettings, useProxy bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if useProxy {
		if strings.TrimSpace(settings.HTTPProxy) != "" || strings.TrimSpace(settings.HTTPSProxy) != "" {
			proxyConfig := &httpproxy.Config{
				HTTPProxy:  strings.TrimSpace(settings.HTTPProxy),
				HTTPSProxy: strings.TrimSpace(settings.HTTPSProxy),
				NoProxy:    strings.TrimSpace(settings.NoProxy),
			}
			proxyFunc := proxyConfig.ProxyFunc()
			transport.Proxy = func(req *http.Request) (*url.URL, error) {
				return proxyFunc(req.URL)
			}
		} else {
			transport.Proxy = http.ProxyFromEnvironment
		}
	}

	guard := &addressGuard{allowPrivate: settings.AllowPrivateNetworks}
	client := &http.Client{
		Timeout:   upstreamTimeout,
		Transport: &guardedTransport{base: transport, guard: guard},
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("zu viele Weiterleitungen")
		}
		return nil
	}
	return client
}

type guardedTransport struct {
	base  *http.Transport
	guard *addressGuard
}

func (transport *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return nil, fmt.Errorf("nicht unterstütztes Protokoll %q", req.URL.Scheme)
	}
	if err := transport.guard.check(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	return transport.base.RoundTrip(req)
}

type addressGuard struct {
	allowPrivate bool
}

func (guard *addressGuard) check(ctx context.Context, host string) error {
	if host == "" {
		return errors.New("Upstream-URL ohne Host")
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		resolved, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			// The proxy may be the only one able to resolve the name. Without a
			// resolvable address there is nothing local to protect.
			return nil
		}
		for _, addr := range resolved {
			ips = append(ips, addr.IP)
		}
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return fmt.Errorf("Upstream-Host %s zeigt auf eine gesperrte Adresse", host)
		}
		if !guard.allowPrivate && ip.IsPrivate() {
			return fmt.Errorf("Upstream-Host %s liegt in einem privaten Netz; ein Admin kann private Netze in den Helm-Einstellungen freigeben", host)
		}
	}
	return nil
}
