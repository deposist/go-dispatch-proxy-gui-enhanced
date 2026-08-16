//go:build openwrt

package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

var proxy ProxyServer

func main() {
	log.SetOutput(os.Stdout)

	listenAddr := flag.String("listen", "0.0.0.0", "listen address")
	listenPort := flag.Int("port", 8080, "listen port")
	tunnelMode := flag.Bool("tunnel", false, "forward accepted TCP connections to backend targets instead of acting as HTTP/SOCKS proxy")
	transparentMode := flag.Bool("transparent", false, "transparent TCP proxy mode for firewall REDIRECT/TPROXY traffic")
	backendsCSV := flag.String("backends", "", "comma-separated backend list: ip[@weight] for proxy mode, host:port[@weight] for tunnel mode")
	autoInterfaces := flag.Bool("auto-interfaces", true, "auto-discover usable local IPv4 interfaces")
	selectedInterfacesCSV := flag.String("interfaces", "", "comma-separated exact interface names allowed for auto-discovery")
	includePrefixes := flag.String("include-prefixes", "usb,rndis,wwan,eth,enx", "comma-separated interface-name prefixes used by auto-discovery")
	excludePrefixes := flag.String("exclude-prefixes", "lo,br-,docker,veth,tun,tap,wg", "comma-separated interface-name prefixes excluded by auto-discovery")
	smart := flag.Bool("smart", false, "adaptive balancing: scale user weights at runtime by interface health (default: plain weighted round robin)")
	flag.Parse()

	var backends []string
	if strings.TrimSpace(*backendsCSV) != "" {
		backends = append(backends, splitCSV(*backendsCSV)...)
	}
	if *autoInterfaces && !*tunnelMode {
		backends = append(backends, discoverInterfaceBackends(splitCSV(*selectedInterfacesCSV), splitCSV(*includePrefixes), splitCSV(*excludePrefixes))...)
	}
	backends = uniqueStrings(backends)
	if len(backends) == 0 {
		log.Fatalf("no backends configured or discovered")
	}

	logger := func(msg string) {
		log.Print(msg)
	}

	cfg := DefaultDispatchConfig()
	cfg.Smart = *smart

	var err error
	if *transparentMode {
		err = proxy.StartTransparent(*listenAddr, *listenPort, backends, logger)
	} else {
		err = proxy.StartWithConfig(*listenAddr, *listenPort, *tunnelMode, backends, logger, &cfg)
	}
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("dispatch-proxy-openwrt listening on %s:%d with backends: %s", *listenAddr, *listenPort, strings.Join(backends, ","))

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	proxy.Stop()
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func discoverInterfaceBackends(selectedInterfaces, includePrefixes, excludePrefixes []string) []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}

	selected := make(map[string]struct{}, len(selectedInterfaces))
	for _, name := range selectedInterfaces {
		if name != "" {
			selected[strings.ToLower(name)] = struct{}{}
		}
	}

	var backends []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		if len(selected) > 0 {
			if _, ok := selected[name]; !ok {
				continue
			}
		} else {
			if matchesAnyPrefix(name, excludePrefixes) || len(includePrefixes) > 0 && !matchesAnyPrefix(name, includePrefixes) {
				continue
			}
		}

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4[0] == 127 || ip4[0] == 169 && ip4[1] == 254 {
				continue
			}
			backends = append(backends, fmt.Sprintf("%s@1", ip4.String()))
		}
	}
	return backends
}

func matchesAnyPrefix(value string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if prefix != "" && strings.HasPrefix(value, strings.ToLower(prefix)) {
			return true
		}
	}
	return false
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		addr := value
		weight := ""
		if base, w, ok := strings.Cut(value, "@"); ok {
			addr = strings.TrimSpace(base)
			if n, err := strconv.Atoi(strings.TrimSpace(w)); err == nil && n > 0 {
				weight = fmt.Sprintf("@%d", n)
			}
		}
		if addr == "" {
			continue
		}
		normalized := addr + weight
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	return out
}
