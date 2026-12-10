package app

import (
	"context"
	"net"
	"net/netip"
	"slices"

	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// setupService backs the first-run setup page.
type setupService struct {
	sys   *sysconfig.Service
	addrs func() ([]net.Addr, error)
}

func newSetupService(sys *sysconfig.Service) *setupService {
	return &setupService{sys: sys, addrs: net.InterfaceAddrs}
}

// Done: the setup was finished or skipped (the stored marker), nothing else. Device networks that the environment
// sets do not make a new installation old: whether networks are configured is NetworksConfigured, which the
// dashboard asks so that an installation configured by environment is not pushed into the setup (#1378).
func (s *setupService) Done() bool { return s.sys.SetupDone() }

func (s *setupService) Finish(ctx context.Context, actor string) error {
	return s.sys.MarkSetupDone(ctx, actor)
}

func (s *setupService) NetworksConfigured() bool { return len(s.sys.Snapshot().DeviceNetworks) > 0 }

// Suggestions lists the private IPv4 subnets of the machine's own interfaces. The
// setup shows them as a proposal; nothing is configured until the admin saves.
func (s *setupService) Suggestions() []netip.Prefix {
	addrs, err := s.addrs()
	if err != nil {
		return nil
	}
	return privateSubnets(addrs)
}

// privateSubnets turns interface addresses into the private IPv4 networks they
// sit in (never loopback, link-local, public or IPv6 ones), deduplicated. Only a
// network that one scan accepts is suggested (at most /22): the setup ticks the scan
// for what it suggests, and the default Docker bridge (a /16 with no devices on it)
// or a mistyped mask must not put half the private space in the field (#1325).
func privateSubnets(addrs []net.Addr) []netip.Prefix {
	var out []netip.Prefix
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		ones, _ := ipn.Mask.Size()
		if !ip.Is4() || !ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		p := netip.PrefixFrom(ip, ones).Masked()
		if discovery.FitsOneScan(p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
