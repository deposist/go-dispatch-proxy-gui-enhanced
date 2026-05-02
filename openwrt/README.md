# OpenWrt package

This folder contains an OpenWrt package wrapper for the dispatcher daemon.
It builds the Go code with the `openwrt` build tag, so the Fyne desktop GUI is
excluded and only the router daemon is compiled.

## Modes

- HTTP/SOCKS proxy mode: clients explicitly use the router as HTTP, SOCKS4,
  SOCKS4a, or SOCKS5 proxy on the configured listen port.
- Transparent TCP mode: OpenWrt firewall redirects LAN TCP flows to the daemon.
  The daemon reads the original destination with `SO_ORIGINAL_DST` and dispatches
  each TCP connection through one selected phone interface.
- Tunnel mode: every accepted TCP connection is forwarded to one configured
  `host:port` backend.

This is connection-level dispatching. It can speed up multi-connection download
managers, but one single TCP connection still uses one phone.

## Router configuration

Enable the daemon:

```sh
uci set dispatch-proxy.main.enabled='1'
uci set dispatch-proxy.main.listen_addr='0.0.0.0'
uci set dispatch-proxy.main.listen_port='8080'
uci set dispatch-proxy.main.auto_interfaces='1'
uci commit dispatch-proxy
/etc/init.d/dispatch-proxy enable
/etc/init.d/dispatch-proxy restart
```

For transparent LAN TCP dispatch, also enable transparent mode and add a firewall
redirect. The package installs `50-dispatch-proxy-transparent.nft`, which
redirects only LAN TCP traffic to public IPv4 destinations. Router access and
private/local networks are excluded:

```sh
uci set dispatch-proxy.main.transparent_mode='1'
uci commit dispatch-proxy
/etc/init.d/dispatch-proxy restart
/etc/init.d/firewall restart
```

If auto-discovery selects the wrong interfaces, disable it and add backends
manually:

```sh
uci set dispatch-proxy.main.auto_interfaces='0'
uci add dispatch-proxy backend
uci set dispatch-proxy.@backend[-1].enabled='1'
uci set dispatch-proxy.@backend[-1].address='192.168.42.129'
uci set dispatch-proxy.@backend[-1].weight='1'
uci commit dispatch-proxy
/etc/init.d/dispatch-proxy restart
```

Android USB tethering commonly appears as `usb0`, `usb1`, etc. iPhone tethering
often appears as `ethX`/`enx...` depending on drivers.
