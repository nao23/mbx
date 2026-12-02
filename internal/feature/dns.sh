# The VM's DNS goes through dnsmasq on 127.0.0.1: microsandbox's DNS returns SERVFAIL for non-EDNS answers over
# 512 bytes, and musl programs (static binaries such as uv) fail the whole lookup on it ("Try again"). dnsmasq
# asks with EDNS
if ! command -v dnsmasq >/dev/null; then
  echo "mbx: no dnsmasq in the image; DNS goes to microsandbox's directly" >&2
  exit 0
fi

# msb writes /etc/resolv.conf on every boot; its nameservers are kept for dnsmasq
mkdir -p /run/mbx
if [ "$(cat /etc/resolv.conf)" != "nameserver 127.0.0.1" ]; then
  cp /etc/resolv.conf /run/mbx/resolv.conf.msb
fi

pid=/run/mbx/dnsmasq.pid
if [ "$(cat "/proc/$(cat "$pid" 2>/dev/null)/comm" 2>/dev/null)" != dnsmasq ]; then
  dnsmasq --resolv-file=/run/mbx/resolv.conf.msb --listen-address=127.0.0.1 --bind-interfaces --no-hosts \
    --cache-size=1000 --pid-file="$pid"
fi

echo "nameserver 127.0.0.1" >/etc/resolv.conf
