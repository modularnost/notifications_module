package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"time"
)

// Reject special-use networks beyond the private, local and multicast ranges
// covered by netip. Only allocated IPv6 global unicast space is eligible.
var specialNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var globalIPv6 = netip.MustParsePrefix("2000::/3")
var errUnsafe = errors.New("destination not allowed")

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	for _, prefix := range specialNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

type outbound struct {
	lookup  func(context.Context, string, string) ([]netip.Addr, error)
	connect func(context.Context, string, string) (net.Conn, error)
	roots   *x509.CertPool
}

func (n outbound) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return nil, errUnsafe
	}
	if num, err := strconv.ParseUint(port, 10, 16); err != nil || num == 0 {
		return nil, errUnsafe
	}
	ips, err := n.lookup(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errUnsafe
	}
	for _, ip := range ips {
		if !publicAddress(ip) {
			return nil, errUnsafe
		}
	}
	// Dial only the checked numeric address. TLS still verifies the original host.
	for _, ip := range ips {
		var conn net.Conn
		conn, err = n.connect(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

func (n outbound) tlsConfig(host string) *tls.Config {
	return &tls.Config{ServerName: host, RootCAs: n.roots, MinVersion: tls.VersionTLS12}
}

func adapters(store *settingsStore) map[string]sender {
	n := outbound{lookup: net.DefaultResolver.LookupNetIP, connect: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
	senders := chatAdapters(store, nil)
	senders["smtp"] = n.smtpSender(store)
	senders["webhook"] = n.webhookSender(store)
	return senders
}

func networkFailure(err error) sendResult {
	var cert *tls.CertificateVerificationError
	if errors.Is(err, errUnsafe) || errors.As(err, &cert) {
		return sendResult{outcome: rejected}
	}
	return sendResult{outcome: temporary}
}
