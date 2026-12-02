#!/usr/bin/env bash
# Turn a Raspberry Pi with DietPi (or Debian) into the travel node. Run it as
# root on the Pi, from this directory:
#
#   sudo ./install.sh --pasadizo pasadizo-<version>-linux-arm64.tar.gz \
#       --didban ./didban [--check ./pasadizo-check]
#
# Before it runs, /etc/didban/travel.env must exist (see travel.env.example).
#
# It is safe to run again: every file is replaced and every NetworkManager
# profile it owns is made again. NetworkManager takes over eth0 and wlan0 at
# the next boot, so reboot when it is done.
#
# WARNING: after the reboot eth0 is a port of the LAN bridge, and the bridge
# hands out addresses (DHCP). Do not leave eth0 in a network that has its own
# DHCP server, such as the house LAN.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ENV=/etc/didban/travel.env

usage() {
	echo "usage: $0 --pasadizo <archive.tar.gz> --didban <binary> [--check <pasadizo-check binary>]" >&2
	exit 2
}

PASADIZO="" DIDBAN="" CHECK=""
while [ $# -gt 0 ]; do
	case "$1" in
	--pasadizo) PASADIZO="${2:-}" && shift 2 ;;
	--didban) DIDBAN="${2:-}" && shift 2 ;;
	--check) CHECK="${2:-}" && shift 2 ;;
	*) usage ;;
	esac
done
[ -n "$PASADIZO" ] && [ -n "$DIDBAN" ] || usage
[ "$(id -u)" -eq 0 ] || { echo "run as root" >&2 && exit 1; }
[ -r "$ENV" ] || { echo "$ENV is missing; start from travel.env.example" >&2 && exit 1; }

set -a
# shellcheck source-path=SCRIPTDIR source=travel.env.example
. "$ENV"
set +a
chmod 600 "$ENV"

step() { printf '== %s\n' "$*"; }

step "packages"
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends network-manager dnsmasq-base iw gettext-base nftables python3 curl >/dev/null

step "the old chopper tunnel service, if it is still here"
systemctl disable --now sing-box-tun tun-failover prometheus-node-exporter 2>/dev/null || true
/usr/local/sbin/tun-routes down 2>/dev/null || true
rm -rf /etc/systemd/system/sing-box-tun.service /etc/systemd/system/tun-failover.service \
	/usr/local/sbin/tun-routes /usr/local/sbin/tun-failover /etc/sing-box-tun /etc/sysctl.d/99-tunnel.conf

step "forwarding, and loose reverse-path checks (replies come back on the TUN)"
cat >/etc/sysctl.d/90-travel.conf <<'SYSCTL'
net.ipv4.ip_forward = 1
net.ipv4.conf.all.rp_filter = 2
net.ipv4.conf.default.rp_filter = 2
SYSCTL
sysctl -q --system

step "pasadizo"
getent passwd pasadizo >/dev/null || useradd --system --no-create-home --shell /usr/sbin/nologin pasadizo
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
tar -xzf "$PASADIZO" -C "$tmp"
install -m 0755 "$tmp/pasadizo" /usr/local/bin/pasadizo
install -d -m 0750 -o root -g pasadizo /etc/pasadizo-travel
# No Iran split here: everything goes home, where the house's gateway splits
# it exactly as for VLAN 80. The rule sets of the first version go.
rm -rf /etc/pasadizo-travel/rules
# Only the TRAVEL_ variables are replaced, so nothing else in the JSON moves.
envsubst "$(compgen -v TRAVEL_ | sed 's/^/$/' | tr '\n' ' ')" <"$HERE/pasadizo-travel.json" >"$tmp/config.json"
/usr/local/bin/pasadizo check -c "$tmp/config.json"
install -m 0640 -o root -g pasadizo "$tmp/config.json" /etc/pasadizo-travel/config.json

step "didban"
install -m 0755 "$DIDBAN" /usr/local/bin/didban
install -d -m 0755 /etc/didban
install -m 0644 "$HERE/didban.toml" /etc/didban/didban.toml
{
	printf 'DIDBAN_TUNNEL__SECRET=%s\n' "$TRAVEL_CLASH_SECRET"
	# The token the phone of a trusted hotspot sends (the didban-droid app).
	if [ -n "${TRAVEL_DIDBAN_TOKEN:-}" ]; then
		printf 'DIDBAN_TRAVEL__TOKEN=%s\n' "$TRAVEL_DIDBAN_TOKEN"
	fi
} >/etc/didban/didban.env
chmod 600 /etc/didban/didban.env

if [ -n "$CHECK" ]; then
	step "pasadizo-check (the page at http://10.81.0.1:8444)"
	install -m 0755 "$CHECK" /usr/local/bin/pasadizo-check
	install -m 0644 "$HERE/pasadizo-check.service" /etc/systemd/system/
	systemctl daemon-reload
	systemctl enable --now pasadizo-check
	systemctl restart pasadizo-check
fi

step "firewall"
# The uplink is somebody else's network: it reaches nothing but SSH from the
# house networks, and cannot route into the LAN. The portal mode's NAT is here.
export TRAVEL_SETUP_SUBNET="${TRAVEL_SETUP_SUBNET:-10.82.0.0/24}"
export TRAVEL_SSH_FROM="${TRAVEL_SSH_FROM:-192.168.78.0/24, 192.168.80.0/24}"
envsubst "$(compgen -v TRAVEL_ | sed 's/^/$/' | tr '\n' ' ')" <"$HERE/travel-firewall.nft" >"$tmp/nftables.conf"
nft -c -f "$tmp/nftables.conf"
install -m 0644 "$tmp/nftables.conf" /etc/nftables.conf
systemctl enable nftables
systemctl restart nftables

step "logs that survive a reboot"
install -d -m 2755 -g systemd-journal /var/lib/travel-journal
install -m 0644 "$HERE/var-log-journal.mount" /etc/systemd/system/
install -d -m 0755 /etc/systemd/journald.conf.d
install -m 0644 "$HERE/journald-travel.conf" /etc/systemd/journald.conf.d/travel.conf
systemctl daemon-reload
systemctl enable --now var-log-journal.mount
systemctl restart systemd-journald
journalctl --flush

step "accounts"
# DietPi's own login keeps its SSH keys but loses its password: it has
# passwordless sudo, and SSH takes keys only.
getent passwd dietpi >/dev/null && passwd -l dietpi >/dev/null

step "units"
install -m 0755 "$HERE/travel-routes" /usr/local/sbin/travel-routes
install -m 0755 "$HERE/travel-selftest" /usr/local/sbin/travel-selftest
install -m 0644 "$HERE/travel-policy.service" "$HERE/pasadizo-travel.service" "$HERE/didban.service" /etc/systemd/system/
systemctl daemon-reload

step "NetworkManager"
install -d -m 0755 /etc/NetworkManager/conf.d /etc/NetworkManager/dnsmasq-shared.d
install -m 0644 "$HERE/nm-didban.conf" /etc/NetworkManager/conf.d/didban.conf
install -m 0644 "$HERE/dnsmasq-shared.conf" /etc/NetworkManager/dnsmasq-shared.d/didban.conf
# Until the reboot, eth0 and wlan0 stay with ifupdown: if NetworkManager took
# them now, eth0 would join the bridge and hand out addresses on whatever
# network it is plugged into, and an SSH session over either would drop.
cat >/etc/NetworkManager/conf.d/zz-didban-install.conf <<'HOLD'
[keyfile]
unmanaged-devices=interface-name:eth0;interface-name:wlan0
HOLD
systemctl enable NetworkManager
systemctl restart NetworkManager

profile() {
	local name="$1"
	shift
	nmcli -t -f NAME connection show | grep -qxF "$name" && nmcli connection delete "$name" >/dev/null
	nmcli connection add con-name "$name" "$@" >/dev/null
}

# Shared mode runs dnsmasq (dnsmasq-base) for DHCP and DNS; without the
# binary the bridge fails to activate. autoconnect-ports brings eth0 and the
# LAN Wi-Fi up with it.
profile lan-bridge type bridge ifname "$TRAVEL_LAN_BRIDGE" bridge.stp no \
	ipv4.method shared ipv4.addresses "$TRAVEL_LAN_ADDRESS" ipv6.method disabled \
	connection.autoconnect yes connection.autoconnect-ports true
profile lan-eth0 type ethernet ifname eth0 \
	connection.controller "$TRAVEL_LAN_BRIDGE" connection.port-type bridge connection.autoconnect yes
# The LAN's own Wi-Fi on the USB dongle; it comes up whenever the dongle is in.
# 5 GHz: with the RTL88x2BU (rtw88_8822bu) on 2.4 GHz the access point came
# up but sent no beacon that any scan saw (2026-12-02), and 5 GHz keeps the
# LAN off the band of a 2.4 GHz hotspot uplink. WPA2 with CCMP only, and no WPS (NetworkManager's access
# point advertised it, found 2026-12-02).
profile lan-wifi type wifi ifname "$TRAVEL_LAN_WIFI_IFACE" ssid "$TRAVEL_LAN_SSID" \
	802-11-wireless.mode ap 802-11-wireless.band "${TRAVEL_LAN_WIFI_BAND:-a}" \
	802-11-wireless.channel "${TRAVEL_LAN_WIFI_CHANNEL:-36}" \
	wifi-sec.key-mgmt wpa-psk wifi-sec.psk "$TRAVEL_LAN_PSK" \
	wifi-sec.proto rsn wifi-sec.pairwise ccmp wifi-sec.group ccmp wifi-sec.wps-method disabled \
	connection.controller "$TRAVEL_LAN_BRIDGE" connection.port-type bridge connection.autoconnect yes
# The setup network on the built-in radio; didban brings it up and down.
profile didban-setup type wifi ifname "$TRAVEL_UPLINK_IFACE" ssid "$TRAVEL_SETUP_SSID" \
	802-11-wireless.mode ap 802-11-wireless.band bg \
	wifi-sec.key-mgmt wpa-psk wifi-sec.psk "$TRAVEL_SETUP_PSK" wifi-sec.wps-method disabled \
	ipv4.method shared ipv4.addresses "$TRAVEL_SETUP_ADDRESS" ipv6.method disabled \
	connection.autoconnect no
if [ -n "${TRAVEL_UPLINK_SSID:-}" ]; then
	args=(type wifi ifname "$TRAVEL_UPLINK_IFACE" ssid "$TRAVEL_UPLINK_SSID"
		connection.autoconnect yes connection.autoconnect-priority "${TRAVEL_UPLINK_PRIORITY:-10}")
	[ -n "${TRAVEL_UPLINK_PSK:-}" ] && args+=(wifi-sec.key-mgmt wpa-psk wifi-sec.psk "$TRAVEL_UPLINK_PSK")
	profile "$TRAVEL_UPLINK_SSID" "${args[@]}"
fi

step "radio: country, power"
# The regulatory domain decides the country code an access point broadcasts
# in its beacons; it is TRAVEL_WIFI_COUNTRY (Spain by default), never Iran.
# 5 GHz channel 36 is allowed in ES.
country="${TRAVEL_WIFI_COUNTRY:-ES}"
printf 'options cfg80211 ieee80211_regdom=%s\n' "$country" >/etc/modprobe.d/cfg80211-regdom.conf
/usr/sbin/iw reg set "$country"
# The LAN access point sends at 10 dBm (lan-wifi-txpower), and the uplink
# uses Wi-Fi power saving (wifi.powersave=3).
install -d -m 0755 /etc/NetworkManager/dispatcher.d
install -m 0755 "$HERE/lan-wifi-txpower" /etc/NetworkManager/dispatcher.d/50-lan-wifi-txpower
# Bluetooth is not used: off in the firmware and its services stopped.
config=/boot/firmware/config.txt
[ -f "$config" ] || config=/boot/config.txt
grep -q '^dtoverlay=disable-bt' "$config" || printf 'dtoverlay=disable-bt\n' >>"$config"
systemctl disable --now hciuart bluetooth 2>/dev/null || true

step "ifupdown keeps only the loopback from the next boot"
if [ ! -e /etc/network/interfaces.before-travel ]; then
	cp -a /etc/network/interfaces /etc/network/interfaces.before-travel
	[ -d /etc/network/interfaces.d ] && cp -a /etc/network/interfaces.d /etc/network/interfaces.d.before-travel
fi
rm -f /etc/network/interfaces.d/eth0.conf /etc/network/interfaces.d/wlan0.conf
cat >/etc/network/interfaces <<'IFACES'
# The travel node: NetworkManager owns eth0, wlan0 and the LAN bridge
# (didban deploy/travel/install.sh). The old file is interfaces.before-travel.
auto lo
iface lo inet loopback
IFACES

# From the next boot NetworkManager owns eth0 and wlan0 (no restart now).
rm -f /etc/NetworkManager/conf.d/zz-didban-install.conf

step "services"
systemctl enable travel-policy pasadizo-travel didban
systemctl restart travel-policy pasadizo-travel
systemctl is-active travel-policy pasadizo-travel

cat <<'DONE'
== done
Reboot to hand eth0 and wlan0 to NetworkManager: systemctl reboot
After the reboot, check the node from a LAN client's place:
  sudo travel-selftest --fail-closed
WARNING: unplug eth0 from any network with its own DHCP server first; after
the reboot the LAN bridge hands out 10.81.0.0/24 on it.
DONE
