package auth

import (
	"net/netip"
	"strings"
)

// ClientIP returns the address rate limits count a client by. IPv6 addresses count by their /64,
// which one client commonly holds whole.
func ClientIP(trustProxy bool, address netip.Addr, forwarded *string) string {
	client := address
	if trustProxy && forwarded != nil {
		last := strings.Trim((*forwarded)[strings.LastIndexByte(*forwarded, ',')+1:], " ")
		if last != "" {
			parsed, ok := parseAddress(last)
			if !ok {
				return last
			}
			client = parsed
		}
	}
	// A socket that listens on [::] sees IPv4 clients as ::ffff:a.b.c.d, which all share one /64.
	client = client.Unmap().WithZone("")
	if client.Is4() {
		return client.String() + ":0"
	}
	network := client.As16()
	clear(network[8:])
	if strings.HasPrefix(string(network[:]), "\x00\x64\xff\x9b\x00\x00\x00\x00") {
		return "[64:ff9b::0.0.0.0]:0"
	}
	return "[" + netip.AddrFrom16(network).String() + "]:0"
}

func parseAddress(s string) (netip.Addr, bool) {
	if strings.Contains(s, "%") {
		return netip.Addr{}, false
	}
	address, err := netip.ParseAddr(s)
	if err != nil && strings.Count(s, "::") == 1 {
		// "::" may also stand for no group at all.
		whole := strings.Trim(strings.Replace(s, "::", ":", 1), ":")
		if strings.Count(whole, ":") == 7 {
			address, err = netip.ParseAddr(whole)
		}
	}
	return address, err == nil
}
