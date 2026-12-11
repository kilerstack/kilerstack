package runner

import (
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// A network list limits the hosts a worker may connect to (Deno --allow-net).
//
//	X-Gb-Net absent      any host (--allow-net)
//	X-Gb-Net: -          no network (no --allow-net)
//	X-Gb-Net: a.com,b:8080  only these hosts (--allow-net=a.com,b:8080)

// NoNet is the X-Gb-Net value of an empty list.
const NoNet = "-"

// MaxNetHosts caps the length of a network list.
const MaxNetHosts = 64

var hostnameRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeHost checks one entry of a network list: a host name or an IP
// address, optionally with a port ("api.example.com", "10.0.0.5:8080",
// "[::1]:9000"). It returns the entry in lower case. Wildcards, schemes,
// paths and user info are refused.
func NormalizeHost(h string) (string, error) {
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "" || len(h) > 260 {
		return "", errors.New("empty or too long host")
	}
	host, port := h, ""
	if strings.HasPrefix(h, "[") { // [v6] or [v6]:port
		end := strings.Index(h, "]")
		if end < 0 {
			return "", errors.New("bad IPv6 address")
		}
		host, port = h[1:end], strings.TrimPrefix(h[end+1:], ":")
		if h[end+1:] != "" && !strings.HasPrefix(h[end+1:], ":") {
			return "", errors.New("bad IPv6 address")
		}
		if ip := net.ParseIP(host); ip == nil || ip.To4() != nil {
			return "", errors.New("bad IPv6 address")
		}
	} else {
		if i := strings.LastIndex(h, ":"); i >= 0 {
			host, port = h[:i], h[i+1:]
			if port == "" {
				return "", errors.New("empty port")
			}
		}
		if net.ParseIP(host) == nil && (len(host) > 253 || !hostnameRe.MatchString(host)) {
			return "", errors.New("not a host name or IP address")
		}
	}
	if port != "" || strings.HasSuffix(h, ":") {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", errors.New("bad port")
		}
	}
	return h, nil
}

// EncodeNet makes the X-Gb-Net value of a list. nil means any host ("").
func EncodeNet(hosts []string) string {
	if hosts == nil {
		return ""
	}
	if len(hosts) == 0 {
		return NoNet
	}
	return strings.Join(hosts, ",")
}

// ParseNet reads an X-Gb-Net value: nil for any host, an empty list for no
// network, otherwise the checked hosts.
func ParseNet(v string) ([]string, error) {
	switch v {
	case "":
		return nil, nil
	case NoNet:
		return []string{}, nil
	}
	parts := strings.Split(v, ",")
	if len(parts) > MaxNetHosts+1 { // +1: the gateway adds the project's own host
		return nil, errors.New("too many hosts")
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		h, err := NormalizeHost(p)
		if err != nil || h != p {
			return nil, errors.New("bad host in network list")
		}
		out = append(out, h)
	}
	return out, nil
}

// defaultImportHosts are the hosts Deno 2 allows imports from when
// --allow-import has no list.
var defaultImportHosts = []string{"deno.land:443", "jsr.io:443", "esm.sh:443", "cdn.jsdelivr.net:443",
	"raw.githubusercontent.com:443", "gist.githubusercontent.com:443"}

// importArgs is the import permission of a list. A function with a network
// list may import from Deno's default hosts and its listed hosts only;
// otherwise import() of any URL would reach any host.
func importArgs(hosts []string) string {
	if hosts == nil {
		return "--allow-import"
	}
	all := append(append([]string(nil), defaultImportHosts...), hosts...)
	return "--allow-import=" + strings.Join(all, ",")
}

// netArgs is the Deno permission flag of a list ("" for none).
func netArgs(hosts []string) string {
	switch {
	case hosts == nil:
		return "--allow-net"
	case len(hosts) == 0:
		return ""
	default:
		return "--allow-net=" + strings.Join(hosts, ",")
	}
}

func sameNet(a, b []string) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// netLog is the network list for the log line.
func netLog(hosts []string) string {
	switch {
	case hosts == nil:
		return "any"
	case len(hosts) == 0:
		return "none"
	default:
		return strings.Join(hosts, ",")
	}
}
