package config

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
)

func ValidateBBOrigin(origin, token string) error {
	if origin == "" {
		return nil
	}
	if token != "" {
		return errors.New("web.bb_origin cannot be used with web.token")
	}

	invalid := errors.New("web.bb_origin must be a loopback HTTP or HTTPS origin with an explicit port and no path, query, or fragment")
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || origin != u.Scheme+"://"+u.Host {
		return invalid
	}
	host := u.Hostname()
	if host != "localhost" {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() || host != ip.String() {
			return invalid
		}
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || u.Host != net.JoinHostPort(host, strconv.FormatUint(port, 10)) {
		return invalid
	}
	return nil
}
