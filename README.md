# Go Dispatch Proxy GUI Enhanced 1.3
<p align="center">
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/releases/latest">
    <img src="https://img.shields.io/github/v/release/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt?style=for-the-badge&label=latest" alt="Latest release">
  </a>
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/releases">
    <img src="https://img.shields.io/github/downloads/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/total?style=for-the-badge&label=downloads" alt="Downloads">
  </a>
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/actions/workflows/build.yml">
    <img src="https://img.shields.io/github/actions/workflow/status/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/build.yml?branch=main&style=for-the-badge&label=build" alt="Build">
  </a>
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt">
    <img src="https://img.shields.io/github/go-mod/go-version/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt?style=for-the-badge" alt="Go">
  </a>
</p>

Go Dispatch Proxy GUI Enhanced shares outbound TCP connections across multiple
network interfaces. It is useful when several mobile tethering links, USB
modems, Wi-Fi WAN links, or other independent connections are available and the
client application can open many parallel connections.

## Screenshots

### OpenWrt LuCI module

![OpenWrt LuCI Dispatch Proxy page](docs/OpenWRT.png)

### Desktop GUI

![Desktop Dispatch Proxy GUI](docs/DispatchWindows.png)

## What Is New In 1.3

- Health monitor: each selected interface is probed with real TCP connects
  bound to that NIC (not ICMP pings, not the default route). Probes are light
  (one connect every 3 seconds by default).
- Circuit breaker: an interface that fails repeatedly is marked DOWN and gets
  no new connections until it recovers; recovery requires several consecutive
  successful probes (DOWN -> RECOVERING -> HEALTHY), so links do not flap.
- Fast failover: staggered connection racing between interfaces (Happy
  Eyeballs style). The first interface answers within ~300 ms, otherwise the
  next one dials in parallel and the winner is used; losing attempts are
  cancelled.
- Smart balancing (optional): scales the user `@weight` at runtime by health,
  failure rate, and dial latency. Fully off by default; Manual weighted
  round-robin stays the default behavior.
- SOCKS5 UDP ASSOCIATE: the local SOCKS5 listener now supports UDP relay
  (CMD 0x03), and the Tunnel's SOCKS5 upstream carries UDP through a proper
  RFC 1928 UDP relay instead of a TCP stream.
- GUI: explicit service states (Starting/Running/Stopping/Error), no more
  "Running" shown before the backend actually started; per-interface health
  (state, RTT, last success) shown next to each NIC; vanished interfaces are
  removed from the runtime list on Refresh.
- Statistics no longer show giant bogus speeds after a NIC reconnect
  (real elapsed time, counter-reset protection).
- Linux Tunnel mode manages /etc/resolv.conf safely: atomic writes, symlink
  detection (systemd-resolved / NetworkManager get a warning), and rollback on
  a failed or interrupted start.

## How It Works

This is connection-level load balancing, not true MPTCP bonding. Each TCP
connection is assigned to one selected outgoing interface. Tools that open many
parallel connections, such as JDownloader, IDM, aria2, torrent clients, or some
browser/download-manager combinations, can therefore use several links at once.

A single TCP connection still uses one link. One simple browser download may not
combine all phones by itself unless the browser or server opens multiple
connections.

### Balancing Is Not Bonding

```text
What dispatch does:              What it does NOT do:

TCP connection #1 → Wi-Fi 1      one TCP stream
TCP connection #2 → Wi-Fi 2         ├→ Wi-Fi
TCP connection #3 → LTE             ├→ LTE
                                     └→ Wi-Fi 2
```

The bandwidth of a single TCP connection is never summed across links. There is
no packet duplication, no FEC, and no multipath transport.

### No TCP Stream Migration

When an interface dies, its existing TCP connections cannot be moved to another
NIC mid-stream - that would require MPTCP or a remote bonding server. What
dispatch does instead:

- new connections go through a working interface immediately (see Health
  Monitor and Fast Failover below);
- the dead connection is closed properly;
- the application retries on its own and the retry lands on a healthy link.

## Reliability On Unstable Links

The dispatcher tracks each interface's health and reacts within seconds:

```text
Wi-Fi #1 healthy    → actively used
Wi-Fi #1 degrading  → fewer new connections (Smart mode) or breaker countdown
Wi-Fi #1 down       → no new connections; other links take over immediately
Wi-Fi #1 returns    → probes succeed → RECOVERING → HEALTHY → full share again
```

Backend states shown in the GUI:

| State | Meaning | New connections |
| --- | --- | --- |
| Healthy | recent dials/probes succeed | full user weight |
| Degraded | a few consecutive failures | reduced weight (Smart mode) |
| Down | circuit breaker open | none, until recovery |
| Recovering | answering probes again | reduced weight until stable |

Details:

- Health checks are TCP connects to a small set of public endpoints
  (`1.1.1.1:80`, `8.8.8.8:53`), always bound to the checked NIC (Windows:
  `LocalAddr` + `IP_UNICAST_IF`; Linux: source IP + `BindToDevice`), never
  routed through the default path. A single dead probe server does not mark a
  link down (the next target is tried).
- DOWN requires several consecutive failures (default 3); recovery requires
  several consecutive successes (default 2). One lost packet changes nothing.
- Connection racing starts a dial on the next interface only if the current
  one has not connected within the race delay (default 300 ms). Everything is
  bounded by the overall dial timeout (default 10 s).
- Smart balancing can be switched off entirely; with it off, selection is the
  classic weighted round robin driven purely by your `@weight` values. Smart
  mode never rewrites your weights - it only computes a runtime score.

## Protocols

The proxy listener accepts:

- HTTP proxy requests, including `CONNECT` for HTTPS
- SOCKS5, including `CONNECT` and UDP ASSOCIATE (`CMD 0x03`) for UDP relay
- SOCKS4
- SOCKS4a
- Forward mode for forwarding accepted TCP connections to configured backend
  targets

SOCKS5 UDP notes: fragmentation (`FRAG != 0`) is rejected per RFC 1928; the
client endpoint is validated (announced port, or learned from the first
datagram); associations close with the control connection or after an idle
timeout.

Forward mode is not needed for normal internet sharing through phones. It is
only for simple TCP forwarding to configured `host:port` backend targets.

## Tunnel Mode (System Interface)

Tunnel mode creates a virtual TUN network interface and routes the whole
system's IPv4 traffic through it. Each TCP/UDP connection is then dispatched
across the interfaces selected in the list, so every program on the computer
uses the selected links without per-application proxy configuration.

Requirements and behavior:

- **Windows:** run as administrator. The embedded Wintun driver is extracted
  next to the executable on first use.
- **Linux:** run with `sudo` or `CAP_NET_ADMIN`; requires `/dev/net/tun`.
- The virtual interface uses address `198.18.0.1/24`.
- DNS is answered by an in-process relay on `127.0.0.1:53`, forwarded through
  the selected interfaces (default upstreams `1.1.1.1`/`8.8.8.8`).
- IPv4 only. Internet ICMP (ping) forwarding is not implemented.
- With a SOCKS5 upstream configured, UDP flows are relayed through the
  proxy's UDP ASSOCIATE endpoint per RFC 1928 (each flow gets its own
  association; idle flows close after 60 s).

### Linux DNS Handling

On start, Tunnel mode backs up `/etc/resolv.conf`, writes `nameserver
127.0.0.1` atomically (temp file + rename in the same directory), and restores
the original on stop - including after a partially failed start. If
`resolv.conf` is a symlink to a system-managed file (systemd-resolved stub,
NetworkManager), the symlink is replaced (never followed) and restored on
stop, with a warning in the log. Integration with `resolvectl` is not
performed; if the write fails (read-only filesystem), the tunnel start fails
and rolls back its routes rather than leaving the system without DNS.

### Tunnel Limitations

- IPv4 only: the TUN stack has no IPv6 network protocol, and only IPv4 /1
  routes are installed. Native IPv6 traffic bypasses the tunnel entirely.
- Established TCP connections are not migrated between NICs (see above).
- SOCKS5 upstream authentication: only NO-AUTH upstreams are supported.

## OpenWrt Installation

The OpenWrt files are in `openwrt/dispatch-proxy`. The package builds the same
Go dispatcher with the `openwrt` build tag, excluding the desktop Fyne GUI.

### Quick Install For x86_64

For x86/64 OpenWrt routers, use the ready release bundle:

```text
dist/release/dispatch-proxy-openwrt-1.3-x86_64.tar.gz
```

Copy it to the router and run the installer:

```sh
scp dispatch-proxy-openwrt-1.3-x86_64.tar.gz root@192.168.1.1:/tmp/
ssh root@192.168.1.1
cd /tmp
tar -xzf dispatch-proxy-openwrt-1.3-x86_64.tar.gz
cd dispatch-proxy-openwrt-1.3-x86_64
sh ./install.sh
```

The installer copies:

- `/usr/bin/dispatch-proxy`
- `/etc/init.d/dispatch-proxy`
- `/etc/config/dispatch-proxy`
- `/etc/hotplug.d/iface/90-dispatch-proxy`
- LuCI files for `Network -> Dispatch Proxy`

It also enables and restarts the service. Existing binary and UCI config are
backed up as `.bak` files before replacement.

Checksums for every bundle are published as `SHA256SUMS.txt` in each release.

### Build With OpenWrt SDK

1. Install or unpack the OpenWrt SDK for your router target.
2. Copy or symlink the package directory into the SDK package tree:

```sh
mkdir -p package/custom
cp -r /path/to/dispatch_proxy/openwrt/dispatch-proxy package/custom/
```

3. Enable the package:

```sh
make menuconfig
```

Select:

```text
Network -> dispatch-proxy
```

4. Build it:

```sh
make package/custom/dispatch-proxy/compile V=s
```

5. Install the generated `.apk` or `.ipk` on the router, depending on your
   OpenWrt version:

```sh
scp bin/packages/*/*/dispatch-proxy_* root@192.168.1.1:/tmp/
ssh root@192.168.1.1
apk add /tmp/dispatch-proxy_*.apk
```

Older OpenWrt releases may use `opkg` instead:

```sh
opkg install /tmp/dispatch-proxy_*.ipk
```

### Other Router CPUs

The LuCI/init/UCI files are architecture-independent. The daemon binary must be
built for the router CPU.

Common OpenWrt targets map roughly like this:

| OpenWrt arch example | Go build settings |
| --- | --- |
| `x86_64` | `GOOS=linux GOARCH=amd64` |
| `aarch64_cortex-a53`, `aarch64_generic` | `GOOS=linux GOARCH=arm64` |
| `arm_cortex-a7`, `arm_cortex-a9` | `GOOS=linux GOARCH=arm GOARM=7` |
| `arm_arm1176jzf-s_vfp` | `GOOS=linux GOARCH=arm GOARM=6` |
| `mipsel_24kc` | `GOOS=linux GOARCH=mipsle GOMIPS=softfloat` |
| `mips_24kc` | `GOOS=linux GOARCH=mips GOMIPS=softfloat` |
| `riscv64_rva22` | `GOOS=linux GOARCH=riscv64` |

Ready release bundles can be built for common router CPUs:

```text
dispatch-proxy-openwrt-1.3-x86_64.tar.gz
dispatch-proxy-openwrt-1.3-arm64.tar.gz
dispatch-proxy-openwrt-1.3-armv7.tar.gz
dispatch-proxy-openwrt-1.3-armv6.tar.gz
dispatch-proxy-openwrt-1.3-mipsle-softfloat.tar.gz
dispatch-proxy-openwrt-1.3-mips-softfloat.tar.gz
dispatch-proxy-openwrt-1.3-riscv64.tar.gz
```

For proper OpenWrt repository packages (`.apk` on OpenWrt 25.x, `.ipk` on older
releases), build with the OpenWrt SDK for each exact target.

### Configure In LuCI

Open:

```text
Network -> Dispatch Proxy
```

Recommended setup:

- Enable module: on
- Proxy for applications: on
- Proxy port: `8080`
- Transparent for whole LAN: on
- Transparent port: `8081`
- Use selected current connections: on
- In `Channels for dispatch`, check the phones/modems/Wi-Fi WAN links to use

The LuCI page shows current OpenWrt connections with visible columns:

- Use
- Interface
- Connection
- IPv4
- Gateway
- State

When a selected phone is unplugged and plugged back in, the hotplug script
reloads the service. If OpenWrt gives the phone the same interface name, for
example `usb0` or `usb1`, it will be used again automatically. If the interface
name changes, open LuCI and select the new interface.

### Configure By UCI

Example with Proxy and Transparent enabled:

```sh
uci set dispatch-proxy.main.enabled='1'
uci set dispatch-proxy.main.proxy_enabled='1'
uci set dispatch-proxy.main.proxy_port='8080'
uci set dispatch-proxy.main.transparent_enabled='1'
uci set dispatch-proxy.main.transparent_port='8081'
uci set dispatch-proxy.main.auto_interfaces='1'
uci delete dispatch-proxy.main.selected_interfaces
uci add_list dispatch-proxy.main.selected_interfaces='usb0'
uci add_list dispatch-proxy.main.selected_interfaces='usb1'
uci commit dispatch-proxy

/etc/init.d/dispatch-proxy enable
/etc/init.d/dispatch-proxy restart
```

Transparent mode generates `/etc/nftables.d/50-dispatch-proxy-transparent.nft`
and reloads firewall4. The rule redirects LAN TCP traffic to public IPv4
destinations only, so router access and local/private networks stay outside the
proxy loop.

### OpenWrt Limitations

Transparent mode handles TCP over IPv4 only. UDP transparent forwarding
(original destination retrieval for redirected UDP, QUIC, conntrack timeouts)
is a separate subsystem and is not implemented; the transparent listener is
TCP-only by design. UDP clients on the LAN can use the SOCKS5 proxy port with
UDP ASSOCIATE instead. The clean extension point is a second nft REDIRECT rule
for UDP plus a UDP original-destination listener alongside
`StartTransparent` in `transparent_openwrt.go`.

### Verify On OpenWrt

```sh
/etc/init.d/dispatch-proxy status
logread -e dispatch-proxy | tail -30
netstat -ltnp | grep dispatch-proxy
```

You should see listeners similar to:

```text
0.0.0.0:8080  dispatch-proxy
0.0.0.0:8081  dispatch-proxy
```

And logs similar to:

```text
dispatch-proxy-openwrt listening on 0.0.0.0:8081 with backends: 192.168.42.236@1,192.168.158.143@1
```

## Desktop Quick Start

1. Connect the network devices you want to use.
2. Run the application.
3. Click `Refresh Interfaces`.
4. Select one or more interfaces.
5. Adjust each interface weight if needed.
6. Optionally enable `Smart balancing (adaptive)`.
7. Click `Start Proxy`.
8. Configure your browser or download manager to use the local proxy.

Default desktop proxy settings:

- Host: `127.0.0.1`
- Port: `8080`
- Protocol: `HTTP`, `SOCKS5`, `SOCKS4`, or `SOCKS4a`

Different applications can use different protocols on the same host and port at
the same time. The proxy detects the protocol independently for each incoming
connection.

## IPv6 Notes

- Proxy mode (HTTP/SOCKS): IPv6 destinations are supported when the selected
  NIC has a global IPv6 address (the dial uses `tcp6`/`udp6` with that
  address as source). If the NIC has no IPv6 address, the proxy returns a
  clear "no IPv6 address" error instead of failing obscurely.
- Hostname destinations resolve over IPv4 to keep the NIC binding exact.
- Tunnel mode and OpenWrt transparent mode are IPv4-only (see above).

## Testing With Unstable Links (Manual)

For manual verification of the smart dispatcher behavior, an external tool
such as Clumsy (Windows) can degrade one link while the proxy runs:

```text
Lag 500 ms          → RTT-aware weight drops, link still used
Drop 10%            → occasional failures tolerated, link stays Healthy
Drop 30%            → breaker countdown; racing picks the other NIC
Full outage 30 s    → DOWN; recovery after link returns
```

Clumsy is not bundled, not a dependency, and not required for normal
operation - it is only a manual testing aid.

## Future Work / Roadmap

- UDP transparent forwarding on OpenWrt (TPROXY-based).
- IPv6 inside the TUN stack.
- Optional username/password auth for the SOCKS5 upstream.
- True link bonding with a remote aggregator (MPTCP-style) - explicitly out of
  scope today; no packet duplication or FEC hacks are planned.

## Run Desktop App On Linux

Use the prebuilt AppImage from this repository:

```sh
chmod +x build/Go_Dispatch_Proxy_GUI-x86_64.AppImage
./build/Go_Dispatch_Proxy_GUI-x86_64.AppImage
```

The AppImage bundles the application and the X11 libraries needed by Fyne/GLFW.
It still requires a normal Linux graphical session and system OpenGL/graphics
drivers.

## Build Desktop App From Source

Requirements:

- Go 1.24+ or the toolchain from `go.mod`
- A C compiler
- Fyne/GLFW development dependencies for native builds

Run directly:

```sh
go mod tidy
go run .
```

Build a native binary:

```sh
go build -ldflags="-s -w" -o dist/dispatch-proxy-gui .
```

Run the tests (the `openwrt` tag skips the GUI layer, so no X11/CGO is
needed):

```sh
go test -tags openwrt -race ./...
```

## Build Desktop AppImage

The AppImage build script downloads the required Ubuntu X11 development packages
into a local `build/sysroot` directory. It does not install system packages with
`sudo`.

```sh
./scripts/build-appimage.sh
```

Output:

```text
build/Go_Dispatch_Proxy_GUI-x86_64.AppImage
```

## Notes

- OpenWrt Transparent mode currently handles TCP over IPv4 (see OpenWrt
  Limitations above).
- On Linux, interface binding uses `BindToDevice` when an interface name can be
  resolved.
- On Windows, sockets are pinned to their interface with `IP_UNICAST_IF`
  (and `IPV6_UNICAST_IF` for IPv6) in addition to binding the local source
  address.
- On macOS and other platforms, the desktop app binds by local IP address where
  supported by the OS network stack.
- No proxy authentication is implemented on the listener.

## Credits

This project is inspired by the original `go-dispatch-proxy` work by
`extremecoders-re` and the GUI fork this enhanced version was based on.
