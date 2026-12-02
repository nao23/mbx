package feature

import (
	_ "embed"

	"github.com/nao23/mbx/internal/config"
)

//go:embed dns.sh
var dnsScript string

// newDNS relays the VM's DNS through dnsmasq, always (see dns.sh)
func newDNS(*config.Config) (*Feature, error) {
	return &Feature{Name: "dns", Setup: &Setup{"Relay the VM's DNS through dnsmasq, which asks microsandbox's with EDNS", dnsScript}}, nil
}
