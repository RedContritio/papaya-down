package transport

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
)

type publicTargetsKey struct{}

func WithPublicTargets(ctx context.Context) context.Context {
	return WithPublicTargetOnly(ctx)
}

func WithPublicTargetOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicTargetsKey{}, true)
}

func publicOnly(ctx context.Context) bool {
	return ctx.Value(publicTargetsKey{}) == true
}

func ValidateTarget(ctx context.Context, rawURL string) error {
	host, err := targetHost(ctx, rawURL)
	if err != nil || !publicOnly(ctx) {
		return err
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(lookupCtx, "ip", host)
	if err != nil {
		if ctx.Err() != nil {
			return requestContextError(ctx, ctx.Err())
		}
		return apperr.Wrap(apperr.CodeNetwork, "解析链接域名失败", err)
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return privateTargetError()
		}
	}
	return nil
}

func targetHost(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", apperr.New(apperr.CodeInvalidInput, "需要 http(s) 链接")
	}
	host := u.Hostname()
	if !publicOnly(ctx) {
		return host, nil
	}
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return "", privateTargetError()
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !isPublicIP(ip) {
			return "", privateTargetError()
		}
	}
	return host, nil
}

var nonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
}

func isPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range nonPublicRanges {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func privateTargetError() error {
	return apperr.New(apperr.CodeInvalidInput, "链接指向非公网地址")
}

func publicDialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
		ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !isPublicIP(ip) {
				return privateTargetError()
			}
			return nil
		},
	}
}

func ValidatePublicURL(ctx context.Context, rawURL string) error {
	return ValidateTarget(WithPublicTargetOnly(ctx), rawURL)
}
