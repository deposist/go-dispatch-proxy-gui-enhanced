# Go Dispatch Proxy GUI Enhanced 1.2
<p align="center">
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/releases/latest">
    <img src="https://img.shields.io/github/v/release/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt?style=for-the-badge&label=latest" alt="Latest release">
  </a>
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/releases">
    <img src="https://img.shields.io/github/downloads/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/total?style=for-the-badge&label=downloads" alt="Downloads">
  </a>
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/actions/workflows/build.yml">
    <img src="https://img.shields.io/github/actions/workflow/status/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt/build.yml?branch=master&style=for-the-badge&label=build" alt="Build">
  </a>
  <a href="https://github.com/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt">
    <img src="https://img.shields.io/github/go-mod/go-version/deposist/go-dispatch-proxy-gui-enhanced-http-socks4-openwrt?style=for-the-badge" alt="Go">
  </a>
</p>

Go Dispatch Proxy GUI Enhanced shares outbound TCP connections across multiple
network interfaces. It is useful when several mobile tethering links, USB
modems, Wi-Fi WAN links, or other independent connections are available and the
client application can open many parallel connections.

Version 1.2 adds a system-wide Tunnel mode with an optional SOCKS5 upstream,
on top of the 1.1 OpenWrt daemon.

## Screenshots

### OpenWrt LuCI module

![OpenWrt LuCI Dispatch Proxy page](docs/OpenWRT.png)

### Desktop GUI

![Desktop Dispatch Proxy GUI](docs/DispatchWindows.png)

## What Is New In 1.2

- Tunnel mode: a virtual network interface (dispatch-tun) that captures the
  whole system's IPv4 traffic and spreads connections across the selected
  interfaces. No per-application proxy configuration needed.
- SOCKS5 upstream: route tunnel traffic through a local proxy such as Karing
  (TUN off), while the VPN server connections themselves are dispatched
  across your links.
- The old "Tunnel Mode" checkbox (plain TCP forwarder) is now "Forward Mode".
- Stop no longer freezes the window; teardown runs in the background.
- Windows sockets are pinned to their interface with IP_UNICAST_IF.
- OpenWrt: headless daemon, LuCI page, and release bundles for seven router
  CPU families (from 1.1).

## How It Works

This is connection-level load balancing, not true MPTCP bonding. Each TCP
connection is assigned to one selected outgoing interface. Tools that open many
parallel connections, such as JDownloader, IDM, aria2, torrent clients, or some
browser/download-manager combinations, can therefore use several links at once.

A single TCP connection still uses one link. One simple browser download may not
combine all phones by itself unless the browser or server opens multiple
connections.

## Protocols

The proxy listener accepts:

- HTTP proxy requests, including `CONNECT` for HTTPS
- SOCKS5
- SOCKS4
- SOCKS4a
- Forward mode for forwarding accepted TCP connections to configured backend
  targets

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

To use it: select one or more interfaces, check **Tunnel (system interface)**,
and click **Start**.

## OpenWrt Installation

The OpenWrt files are in `openwrt/dispatch-proxy`. The package builds the same
Go dispatcher with the `openwrt` build tag, excluding the desktop Fyne GUI.

### Quick Install For x86_64

For x86/64 OpenWrt routers, use the ready release bundle:

```text
dist/release/dispatch-proxy-openwrt-1.1-x86_64.tar.gz
```

Copy it to the router and run the installer:

```sh
scp dispatch-proxy-openwrt-1.1-x86_64.tar.gz root@192.168.1.1:/tmp/
ssh root@192.168.1.1
cd /tmp
tar -xzf dispatch-proxy-openwrt-1.1-x86_64.tar.gz
cd dispatch-proxy-openwrt-1.1-x86_64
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

The x86_64 release bundle SHA256 is:

```text
7E018869136D79110E1380094A46C195534513CCDD44E4FD182328353466BF3D
```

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
dispatch-proxy-openwrt-1.1-x86_64.tar.gz
dispatch-proxy-openwrt-1.1-arm64.tar.gz
dispatch-proxy-openwrt-1.1-armv7.tar.gz
dispatch-proxy-openwrt-1.1-armv6.tar.gz
dispatch-proxy-openwrt-1.1-mipsle-softfloat.tar.gz
dispatch-proxy-openwrt-1.1-mips-softfloat.tar.gz
dispatch-proxy-openwrt-1.1-riscv64.tar.gz
```

Current release bundle checksums:

```text
7E018869136D79110E1380094A46C195534513CCDD44E4FD182328353466BF3D  dispatch-proxy-openwrt-1.1-x86_64.tar.gz
85AF85C61047299027CE2E220DEC30531155879DC7D0C16050EAF4EEDFDF83E9  dispatch-proxy-openwrt-1.1-arm64.tar.gz
F61F88930E4A2C6594D059D845DE1F8BE4D14429CC6C85B9DF7AED92A90851C7  dispatch-proxy-openwrt-1.1-armv7.tar.gz
E71B80E082DE52BBC1C6728426C34D94075C19AF38852FCB77743ED97974839E  dispatch-proxy-openwrt-1.1-armv6.tar.gz
2FD9BA527C5C4A4534973B555EBEF21CBAB7817F4097F47CACBF6C6914D493DD  dispatch-proxy-openwrt-1.1-mipsle-softfloat.tar.gz
AFE9DE258772798E85A1A7AE26AFB4D217EB11BB9BCFBCEFF7EECA72F2AB956E  dispatch-proxy-openwrt-1.1-mips-softfloat.tar.gz
02D149E6CFB4A1F2FF131609D2F0B03DCA72CC487F205010275C8026D961C9FB  dispatch-proxy-openwrt-1.1-riscv64.tar.gz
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
6. Click `Start Proxy`.
7. Configure your browser or download manager to use the local proxy.

Default desktop proxy settings:

- Host: `127.0.0.1`
- Port: `8080`
- Protocol: `HTTP`, `SOCKS5`, `SOCKS4`, or `SOCKS4a`

Different applications can use different protocols on the same host and port at
the same time. The proxy detects the protocol independently for each incoming
connection.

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

- OpenWrt Transparent mode currently handles TCP over IPv4.
- On Linux, interface binding uses `BindToDevice` when an interface name can be
  resolved.
- On Windows and macOS, the desktop app binds by local IP address where
  supported by the OS network stack.
- No proxy authentication is implemented.

## Credits

This project is inspired by the original `go-dispatch-proxy` work by
`extremecoders-re` and the GUI fork this enhanced version was based on.
