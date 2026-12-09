package authadmin

import (
	"net"
	"strings"
	"testing"
)

func TestSMTPBlocked(t *testing.T) {
	always := []string{"169.254.169.254", "0.0.0.0", "100.64.0.1", "224.0.0.1", "fe80::1"}
	for _, s := range always {
		if smtpBlocked(net.ParseIP(s), true) == "" {
			t.Errorf("%s must be refused even when private targets are allowed", s)
		}
	}
	private := []string{"127.0.0.1", "10.0.0.5", "192.168.1.1", "172.17.0.2", "::1", "fd00::1"}
	for _, s := range private {
		if smtpBlocked(net.ParseIP(s), false) == "" {
			t.Errorf("%s must be refused in production", s)
		}
		if smtpBlocked(net.ParseIP(s), true) != "" {
			t.Errorf("%s may be used on a local instance", s)
		}
	}
	if smtpBlocked(net.ParseIP("93.184.216.34"), false) != "" {
		t.Error("a public address must pass")
	}
}

func TestResolveSMTPTarget(t *testing.T) {
	if _, err := resolveSMTPTarget("127.0.0.1", false); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("loopback in production: %v", err)
	}
	if ip, err := resolveSMTPTarget("127.0.0.1", true); err != nil || !ip.IsLoopback() {
		t.Errorf("loopback on a local instance: %v", err)
	}
}
