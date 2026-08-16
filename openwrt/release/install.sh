#!/bin/sh

set -eu

ARCH="$(uname -m)"
ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
EXPECTED_ARCH="$(cat "$ROOT_DIR/ARCH" 2>/dev/null || echo "")"

if [ -n "$EXPECTED_ARCH" ]; then
	MATCHED=0
	for CANDIDATE in $EXPECTED_ARCH; do
		[ "$ARCH" = "$CANDIDATE" ] && MATCHED=1
	done
else
	MATCHED=1
fi

if [ "$MATCHED" != "1" ]; then
	echo "This bundle is for $EXPECTED_ARCH OpenWrt only. Detected: $ARCH" >&2
	exit 1
fi

echo "Installing Dispatch Proxy 1.1 for OpenWrt ${EXPECTED_ARCH:-$ARCH}..."

/etc/init.d/dispatch-proxy stop 2>/dev/null || true

[ -f /usr/bin/dispatch-proxy ] && cp /usr/bin/dispatch-proxy /usr/bin/dispatch-proxy.bak 2>/dev/null || true
[ -f /etc/config/dispatch-proxy ] && cp /etc/config/dispatch-proxy /etc/config/dispatch-proxy.bak 2>/dev/null || true

cp "$ROOT_DIR/usr/bin/dispatch-proxy" /usr/bin/dispatch-proxy
chmod 0755 /usr/bin/dispatch-proxy

cp "$ROOT_DIR/etc/init.d/dispatch-proxy" /etc/init.d/dispatch-proxy
chmod 0755 /etc/init.d/dispatch-proxy

mkdir -p /etc/hotplug.d/iface
cp "$ROOT_DIR/etc/hotplug.d/iface/90-dispatch-proxy" /etc/hotplug.d/iface/90-dispatch-proxy
chmod 0755 /etc/hotplug.d/iface/90-dispatch-proxy

mkdir -p /www/luci-static/resources/view
cp "$ROOT_DIR/www/luci-static/resources/view/dispatch-proxy.js" /www/luci-static/resources/view/dispatch-proxy.js
chmod 0644 /www/luci-static/resources/view/dispatch-proxy.js

mkdir -p /usr/share/luci/menu.d
cp "$ROOT_DIR/usr/share/luci/menu.d/luci-app-dispatch-proxy.json" /usr/share/luci/menu.d/luci-app-dispatch-proxy.json
chmod 0644 /usr/share/luci/menu.d/luci-app-dispatch-proxy.json

mkdir -p /usr/share/rpcd/acl.d
cp "$ROOT_DIR/usr/share/rpcd/acl.d/luci-app-dispatch-proxy.json" /usr/share/rpcd/acl.d/luci-app-dispatch-proxy.json
chmod 0644 /usr/share/rpcd/acl.d/luci-app-dispatch-proxy.json

if [ ! -f /etc/config/dispatch-proxy ]; then
	cp "$ROOT_DIR/etc/config/dispatch-proxy" /etc/config/dispatch-proxy
	chmod 0600 /etc/config/dispatch-proxy
fi

uci -q batch <<'UCI'
set dispatch-proxy.main.enabled='1'
set dispatch-proxy.main.proxy_enabled='1'
set dispatch-proxy.main.proxy_port='8080'
set dispatch-proxy.main.transparent_enabled='1'
set dispatch-proxy.main.transparent_port='8081'
set dispatch-proxy.main.auto_interfaces='1'
set dispatch-proxy.main.tunnel_mode='0'
commit dispatch-proxy
UCI

/etc/init.d/dispatch-proxy enable
/etc/init.d/dispatch-proxy restart
/etc/init.d/rpcd restart 2>/dev/null || true
/etc/init.d/uhttpd restart 2>/dev/null || true

if command -v fw4 >/dev/null 2>&1; then
	fw4 check >/dev/null 2>&1 && /etc/init.d/firewall reload >/dev/null 2>&1 || true
fi

echo "Done."
echo "Open LuCI: Network -> Dispatch Proxy"
