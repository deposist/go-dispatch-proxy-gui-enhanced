# Changelog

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
