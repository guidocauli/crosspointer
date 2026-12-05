#!/usr/bin/env bash
# CrossPointer installer - Guido Cauli <guido.cauli@gmail.com>
#
# Compiles CrossPointer from the sources next to this script and installs it:
# binaries, application menu entry, udev rule (evdev/uinput on Wayland), and a
# systemd user service. Run as a normal user for a per-user install
# (~/.local), or as root / with --system for /usr/local.
#
#   ./install.sh [--system] [--prefix DIR] [--no-gui] [--no-udev] [--no-service]
#   ./install.sh --uninstall [--system] [--prefix DIR]
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SYSTEM=0; PREFIX=""; GUI=1; UDEV=1; SERVICE=1; UNINSTALL=0

while [ $# -gt 0 ]; do
	case "$1" in
	--system) SYSTEM=1 ;;
	--prefix) PREFIX="${2:?--prefix needs a directory}"; shift ;;
	--no-gui) GUI=0 ;;
	--no-udev) UDEV=0 ;;
	--no-service) SERVICE=0 ;;
	--uninstall) UNINSTALL=1 ;;
	-h|--help) sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
	*) echo "unknown option: $1" >&2; exit 2 ;;
	esac
	shift
done

[ "$(id -u)" -eq 0 ] && SYSTEM=1
if [ -z "$PREFIX" ]; then
	if [ "$SYSTEM" -eq 1 ]; then PREFIX=/usr/local; else PREFIX="$HOME/.local"; fi
fi
BIN="$PREFIX/bin"
APPS="$PREFIX/share/applications"
if [ "$SYSTEM" -eq 1 ]; then UNITDIR="${DESTDIR:-}/etc/systemd/user"; else UNITDIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"; fi
UDEVFILE="${DESTDIR:-}/etc/udev/rules.d/70-crosspointer.rules"
D="${DESTDIR:-}"

say() { printf '==> %s\n' "$*"; }

# uinput_diagnose explains why /dev/uinput is not writable for this user.
uinput_diagnose() {
	say "WARNING: /dev/uinput is not writable by $USER yet"
	ls -l /dev/uinput | sed 's/^/      /'
	grp=$(stat -c %G /dev/uinput 2>/dev/null)
	mode=$(stat -c %a /dev/uinput 2>/dev/null)
	if [ "$grp" != input ] || [ "$mode" != 660 ]; then
		say "  the udev rule was not applied to the device (expected group input, mode 660):"
		say "    check: udevadm test /sys/devices/virtual/misc/uinput 2>&1 | grep -iE 'crosspointer|GROUP|MODE'"
		say "    and that /etc/udev/rules.d/70-crosspointer.rules exists"
	elif id -nG | tr ' ' '\n' | grep -qx input; then
		say "  the device is fine and this session has the input group: is something else (an ACL) denying it?  getfacl /dev/uinput"
	elif getent group input | cut -d: -f4 | tr ',' '\n' | grep -qx "$USER"; then
		say "  $USER is in the input group, but this session started before being added to it:"
		say "  log out and in again (or reboot); 'id -nG' must list input"
	else
		say "  $USER is not in the input group and this session is not the active one at the seat (ssh?):"
		say "  run the installer from the graphical session, or: sudo usermod -aG input $USER and log in again"
	fi
}
sudo_if_needed() { if [ "$(id -u)" -eq 0 ] || [ -n "$D" ]; then "$@"; else sudo "$@"; fi; }

if [ "$UNINSTALL" -eq 1 ]; then
	say "removing CrossPointer from $PREFIX"
	rm -f "$D$BIN/crosspointerd" "$D$BIN/crosspointer" "$D$APPS/crosspointer.desktop" "$UNITDIR/crosspointerd@.service"
	if [ -f "$UDEVFILE" ]; then
		sudo_if_needed rm -f "$UDEVFILE"
		sudo_if_needed rm -f "${DESTDIR:-}/etc/modules-load.d/crosspointer.conf"
		[ -z "$D" ] && sudo_if_needed udevadm control --reload 2>/dev/null || true
	fi
	command -v systemctl >/dev/null && [ -z "$D" ] && systemctl --user daemon-reload 2>/dev/null || true
	say "done (the configuration in ~/.config/crosspointer is kept)"
	exit 0
fi

command -v go >/dev/null || { echo "Go 1.24 or newer is required (pacman -S go / apt install golang)" >&2; exit 1; }
[ -f "$SRC/go.mod" ] || { echo "sources not found in $SRC" >&2; exit 1; }

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT

say "building crosspointerd"
(cd "$SRC" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$TMP/crosspointerd" ./cmd/crosspointerd)
if [ "$GUI" -eq 1 ]; then
	say "building crosspointer (graphical interface)"
	if ! (cd "$SRC" && go build -trimpath -ldflags "-s -w" -o "$TMP/crosspointer" ./cmd/crosspointer); then
		echo "warning: the graphical interface could not be built (C compiler and X11/GL development packages are needed)." >&2
		echo "         continuing with the command line daemon only; use --no-gui to silence this." >&2
		GUI=0
	fi
fi

say "installing into $PREFIX"
install -d "$D$BIN"
install -m 0755 "$TMP/crosspointerd" "$D$BIN/crosspointerd"
if [ "$GUI" -eq 1 ]; then
	install -m 0755 "$TMP/crosspointer" "$D$BIN/crosspointer"
	install -d "$D$APPS"
	cat >"$D$APPS/crosspointer.desktop" <<DESK
[Desktop Entry]
Type=Application
Name=CrossPointer
Comment=Share one mouse between computers (Guido Cauli <guido.cauli@gmail.com>)
Exec=$BIN/crosspointer
Icon=input-mouse
Terminal=false
Categories=Utility;Network;
DESK
fi

if [ "$SERVICE" -eq 1 ]; then
	say "installing the systemd user service (crosspointerd@source / crosspointerd@client)"
	install -d "$UNITDIR"
	cat >"$UNITDIR/crosspointerd@.service" <<UNIT
[Unit]
Description=CrossPointer %i (Guido Cauli <guido.cauli@gmail.com>)
After=graphical-session.target network-online.target
PartOf=graphical-session.target

[Service]
ExecStart=$BIN/crosspointerd %i
Restart=on-failure
RestartSec=3
# 3: another CrossPointer (the GUI) already runs on this system; do not insist
RestartPreventExitStatus=3

[Install]
WantedBy=graphical-session.target
UNIT
fi

if [ "$UDEV" -eq 1 ] && [ -f "$SRC/packaging/70-crosspointer.rules" ]; then
	say "installing the udev rule and loading uinput (virtual mouse and keyboard on Wayland)"
	sudo_if_needed install -D -m 0644 "$SRC/packaging/70-crosspointer.rules" "$UDEVFILE"
	# uinput is a module on most distributions: load it now and at every boot
	echo uinput | sudo_if_needed install -D -m 0644 /dev/stdin "${DESTDIR:-}/etc/modules-load.d/crosspointer.conf"
	if [ -z "$D" ]; then
		if ! [ -d /sys/module/uinput ] && ! sudo_if_needed modprobe uinput; then
			if ! [ -d "/lib/modules/$(uname -r)" ]; then
				say "WARNING: cannot load uinput: the running kernel $(uname -r) has no modules on disk (the kernel was updated): reboot, then it loads by itself"
			else
				say "WARNING: cannot load the uinput kernel module (see the error above)"
			fi
		fi
		sudo_if_needed udevadm control --reload 2>/dev/null || true
		# "add" (not the default "change") so the GROUP/MODE of the rule are applied to
		# a /dev/uinput that already exists
		sudo_if_needed udevadm trigger --action=add --subsystem-match=misc --sysname-match=uinput 2>/dev/null || true
		sudo_if_needed udevadm trigger --subsystem-match=input 2>/dev/null || true
		sudo_if_needed udevadm settle 2>/dev/null || true
		# if udev still left it alone, set it now (the rule keeps it right at every boot)
		if [ -e /dev/uinput ] && { [ "$(stat -c %G /dev/uinput)" != input ] || [ "$(stat -c %a /dev/uinput)" != 660 ]; }; then
			sudo_if_needed chgrp input /dev/uinput 2>/dev/null || true
			sudo_if_needed chmod 660 /dev/uinput 2>/dev/null || true
		fi
		if [ "$(id -u)" -ne 0 ] && [ -e /dev/uinput ] && ! [ -w /dev/uinput ]; then
			uinput_diagnose
		fi
	fi
	if [ -z "$D" ] && [ "$(id -u)" -ne 0 ] && ! id -nG | tr ' ' '\n' | grep -qx input; then
		say "a source using the evdev backend (Niri, Hyprland, Sway...) also reads the mouse and the keyboard: sudo usermod -aG input $USER, then log in again"
	fi
fi

case ":$PATH:" in *":$BIN:"*) ;; *) say "note: $BIN is not in PATH" ;; esac
cat <<EOT

Installed. Next steps:
  crosspointerd id                       show this computer's fingerprint
  crosspointerd pair listen              on the computer that owns the mouse
  crosspointerd pair connect HOST        on the other computers
  crosspointerd config set role source   (or client)
  systemctl --user enable --now crosspointerd@source   (or @client)
Uninstall with: $0 --uninstall$([ "$SYSTEM" -eq 1 ] && echo " --system")
EOT
