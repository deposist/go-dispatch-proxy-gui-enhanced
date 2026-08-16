Go Dispatch Proxy GUI 1.3

This release is about one thing: staying usable when one of your links
misbehaves.

The dispatcher now watches every selected interface and reacts within
seconds. Each link gets a light TCP probe every 3 seconds, sent through that
exact interface (pinned with IP_UNICAST_IF on Windows, SO_BINDTODEVICE on
Linux), so the check cannot quietly succeed over a different route. After a
few failures in a row an interface is marked DOWN and stops receiving new
connections. It comes back through a RECOVERING state and only returns to
full rotation after several good probes, so a flapping link does not bounce
in and out.

Dials also race. If the first interface has not connected within 300 ms, the
next one starts dialing in parallel and whoever finishes first wins; the
losing attempts are cancelled. You stop paying a 10-second timeout just
because Wi-Fi #1 died.

What's new

- Smart balancing, optional and off by default. It scales your @weight at
  runtime using health, failure rate, and dial latency, and never rewrites
  the weights you configured. With the box unchecked, selection is the same
  weighted round robin as before.
- SOCKS5 UDP ASSOCIATE (CMD 0x03) on the local listener, with client
  validation, FRAG != 0 rejection, and idle cleanup.
- Tunnel with a SOCKS5 upstream now relays UDP through a real RFC 1928 UDP
  relay instead of a TCP stream. A 0.0.0.0 relay address is handled the way
  most servers expect.
- Each interface row in the GUI shows its health: state, RTT, last success.

Fixes

- Forward mode was broken (the target host:port was used as the local source
  address, so every dial failed). It works again.
- The GUI no longer shows "Running" before the backend has actually started.
  Proxy and Tunnel have separate states (Starting, Running, Stopping, Error)
  and start errors appear in a dialog.
- Refresh Interfaces drops unplugged adapters completely instead of leaving
  them selectable.
- Speed statistics use real elapsed time and handle counter resets, so
  reconnecting a NIC no longer produces a giant fake spike.
- On Linux, tunnel DNS handling is safe now: atomic writes, symlink
  detection (systemd-resolved setups get a warning), and rollback after a
  failed start.
- SOCKS5 IPv6 destinations dial tcp6/udp6 with the NIC's IPv6 address when
  there is one, and return a clear error when there is not.

Worth knowing

- Balancing is still per connection. A single TCP stream never spans
  multiple links, and dead connections are not migrated. Applications retry,
  and the retry lands on a healthy link. The README explains this in
  detail.
- Tunnel mode and the OpenWrt transparent mode remain IPv4-only.

CI now runs gofmt, vet, tests with the race detector, and all seven OpenWrt
cross-builds on every run. OpenWrt bundles are named 1.3. The full changelog
is in CHANGELOG.md.
