# Changelog

## 1.3 - 2026-08-16

### Health monitoring and failover

The dispatcher now watches every selected interface, so a dead Wi-Fi link
stops receiving connections within seconds instead of after a 10-second dial
timeout.

- Each interface gets a light TCP-connect probe every 3 seconds by default.
  The probe is bound to that exact interface (LocalAddr plus IP_UNICAST_IF on
  Windows, source IP plus SO_BINDTODEVICE on Linux), so it cannot quietly
  ride the default route. If the first probe target is down, the next one is
  tried, so one dead server does not mark your link dead.
- After several consecutive failures (default 3) the backend becomes DOWN
  and gets no new connections. The monitor keeps probing it anyway. To come
  back it goes through RECOVERING and needs several consecutive successes
  (default 2), so a flapping link does not bounce in and out.
- Dials race between interfaces: when the first one has not connected within
  300 ms, the next one starts in parallel and the first success wins. Losing
  attempts are cancelled and release their sockets. The overall dial timeout
  is still 10 s. Think Happy Eyeballs, but between your WAN links.
- Your real dials feed the same statistics. Failures count toward the
  breaker; successes and dial RTT refresh the state.
- Creating a UDP socket no longer counts as proof that a backend is healthy.
  Only real socket errors count.

### Smart balancing (optional)

Off by default, checkbox in the GUI. Your @weight values are left alone; a
runtime effective weight is computed from health state, smoothed failure
rate, and dial latency. Only clearly slow links are penalized, and the lowest
ping is not automatically the best link. Unhealthy links keep a reduced share
instead of being dropped. With the checkbox off, selection is the same
weighted round robin as before.

### SOCKS5 UDP ASSOCIATE

- The local SOCKS5 listener implements CMD 0x03 with proper RFC 1928 framing:
  a UDP endpoint per association, client endpoint validation, FRAG != 0
  rejection, idle timeouts, and cleanup when the control connection closes.
- Tunnel mode with a SOCKS5 upstream now relays UDP through a real UDP
  ASSOCIATE relay instead of tunneling datagrams through a TCP CONNECT
  stream. When the proxy answers 0.0.0.0 as its relay address, the proxy's
  own address is used, which is what most servers expect you to do. Each UDP
  flow gets its own association with a 60 s idle timeout.

### GUI fixes

- Proxy and Tunnel now have explicit states (Stopped, Starting, Running,
  Stopping, Error), tracked separately. Running appears only after the
  backend has actually started, start errors are shown in a dialog,
  duplicate Starts are impossible, and Stop waits for teardown instead of
  freezing.
- Refresh Interfaces rebuilds the runtime NIC list. Unplugged adapters
  disappear completely, also from Start; survivors keep their checkbox and
  weight.
- Each interface row shows its health: state, RTT, and last success.
- Speed statistics use the real elapsed time and handle counter resets, so
  reconnecting a NIC no longer shows giant bogus speeds.

### Platform and lifecycle fixes

- Forward mode was broken: the configured backend target was used as the
  local source address, which made every forward dial fail. Targets now dial
  without a source binding and forwarding works again.
- Linux Tunnel DNS: resolv.conf is backed up, written atomically, symlinks to
  system-managed files (systemd-resolved, NetworkManager) are replaced rather
  than followed and you get a warning about it, and everything is restored on
  stop. A partially failed start rolls its routes back too.
- IPv6 consistency: SOCKS5 IPv6 destinations dial tcp6/udp6 with the NIC's
  IPv6 source address when it has one, and you get a clear error when it does
  not. Hostnames still resolve over IPv4 to keep NIC binding exact.
- Proxy Stop waits, with a bound, for active connections to drain. The DNS
  relay no longer leaks listeners when startup fails, and the health monitor
  is torn down on Stop. Repeated Start/Stop cycles are safe.
- Windows IPv6 sockets are pinned with IPV6_UNICAST_IF alongside
  IP_UNICAST_IF.

### CI

A new checks job runs gofmt verification, go vet, go test (and the race
detector) over the openwrt-tagged core, plus cross-build checks for all seven
OpenWrt target architectures on every run. OpenWrt release bundles are named
1.3.

## 1.2 - 2026-08-16

### Tunnel mode

A new system-wide mode. When enabled, the app creates a virtual network
interface called dispatch-tun, and every program on the computer sends its
traffic through it. Each TCP or UDP connection is then assigned to one of the
interfaces you selected in the list, so multi-connection tools such as
download managers spread their traffic across all selected links.

- Windows uses the bundled Wintun driver; it is extracted next to the
  executable on first run. Run the app as administrator.
- Linux needs /dev/net/tun and root.
- Traffic capture uses two /1 routes (0.0.0.0/1 and 128.0.0.0/1), which beat
  any default route without touching the existing ones. Routes and DNS are
  restored when the tunnel stops.
- DNS is answered by a built-in relay on 127.0.0.1 and resolved through the
  selected links, so name lookups follow the same dispatch.
- Broadcast and multicast discovery packets (NetBIOS, mDNS, SSDP) are dropped
  instead of producing dial errors in the log.
- IPv4 only. Forwarding internet ICMP (ping) is not implemented.

### SOCKS5 upstream (VPN dispatch)

You can now point the tunnel at a local SOCKS5 proxy, for example Karing with
TUN mode turned off. All traffic goes through the proxy, and only the
connections to the VPN server itself are dispatched across the selected
interfaces. This lets a VPN ride on several links at once: each connection
from an application becomes a separate connection to the VPN server, and the
dispatcher spreads those connections across your links. There are two new
fields in the GUI for this: the proxy address (for example 127.0.0.1:1080)
and the VPN server addresses, which bypass the proxy.

### Fixes and changes

- The old "Tunnel Mode" checkbox (a plain TCP forwarder to a fixed
  host:port) is now called "Forward Mode". Its behavior is unchanged.
- Stopping the tunnel no longer freezes the window. Teardown now runs in the
  background and waits at most a few seconds for open connections to drain.
- On Windows, outgoing sockets are pinned to their chosen interface with
  IP_UNICAST_IF, so connections leave through the right link even while the
  tunnel routes are active.
- Stopped the log from filling with UDP dial errors for broadcast traffic.
- OpenWrt: new headless daemon build, LuCI page, and ready-made release
  bundles for seven router CPU families. Proxy and transparent modes can run
  at the same time on separate ports, and if one link fails for a connection
  the daemon retries through another selected link.
