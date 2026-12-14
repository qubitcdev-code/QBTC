package main

import (
	"errors"
	"flag"
	"net/netip"
)

// A zero-value labNetwork uses loopback. Docker addressing is an explicit
// runtime choice and does not change the genesis or the provisioned homes.
type labNetwork struct {
	subnet netip.Prefix
}

func (n *labNetwork) register(flags *flag.FlagSet) {
	flags.Func("docker-subnet", "private IPv4 /24 for the isolated Docker lab", func(value string) error {
		if n.subnet.IsValid() {
			return errors.New("specify --docker-subnet only once")
		}
		p, err := netip.ParsePrefix(value)
		if err != nil || !p.Addr().Is4() || !p.Addr().IsPrivate() || p.Bits() != 24 || p != p.Masked() || value != p.String() {
			return errors.New("expected a canonical RFC 1918 IPv4 /24 network")
		}
		n.subnet = p
		return nil
	})
}

func (n labNetwork) host(index int) netip.Addr {
	if !n.subnet.IsValid() {
		return netip.MustParseAddr("127.0.0.1")
	}
	addr := n.subnet.Addr().As4()
	addr[3] = byte(10 + index)
	return netip.AddrFrom4(addr)
}

func (n labNetwork) allows(addr netip.Addr) bool {
	if !n.subnet.IsValid() {
		return addr.IsLoopback() && addr.Zone() == ""
	}
	for i := 0; i <= validators; i++ {
		if addr == n.host(i) {
			return true
		}
	}
	return false
}
