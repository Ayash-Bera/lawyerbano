package api

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

func callbackClientIP(r *http.Request, trusted []netip.Prefix) (string, error) {
	invalid := errors.New("callback client address unavailable")
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || net.ParseIP(host) == nil {
		return "", invalid
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return "", invalid
	}
	peer = peer.Unmap()
	contains := func(ip netip.Addr) bool {
		for _, prefix := range trusted {
			if prefix.IsValid() && prefix.Bits() > 0 && prefix.Contains(ip) {
				return true
			}
		}
		return false
	}
	if !contains(peer) || len(r.Header.Values("X-Forwarded-For")) == 0 {
		return peer.String(), nil
	}
	raw := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if len(raw) > 4096 {
		return "", invalid
	}
	hops := strings.Split(raw, ",")
	if len(hops) > 32 {
		return "", invalid
	}
	addresses := make([]netip.Addr, len(hops))
	for i, hop := range hops {
		addr, err := netip.ParseAddr(strings.TrimSpace(hop))
		if err != nil || addr.Zone() != "" || addr.IsUnspecified() || addr.IsMulticast() {
			return "", invalid
		}
		addresses[i] = addr.Unmap()
	}
	for i := len(addresses) - 1; i >= 0; i-- {
		if !contains(addresses[i]) {
			return addresses[i].String(), nil
		}
	}
	return "", invalid
}
