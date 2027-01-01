#!/usr/bin/env bash
# Build a ready-to-flash Alpine Linux (armhf) Raspberry Pi Zero W SD card image
# containing Alpine base OS, MonsDVM static armv6 binary, usercfg.txt, cmdline.txt,
# DMRIds.dat (on read-only SD), and a complete diskless read-only apkovl overlay.
#
# Image for everybody. It has no settings of anyone, starts with the setup Wi-Fi and
# without SSH; cmd/checkimage stops the build if it finds anything personal:
#   MQTT_SERVER=wss://host UPDATE_SERVER=https://host \
#   ./alpine/build-sd-image.sh dist/cache/alpine-rpi-3.25.1-armhf.tar.gz dist/sdcard [dist/monsdvm-rpi0w-alpine.img]
#
# Image for your own hotspot, never to be shared. These settings need PERSONAL=1:
#   PERSONAL=1 MONSDVM_CONFIG=my/monsdvm.json WPA_CONF=my/wpa_supplicant.conf \
#   RSSI_FILE=my/RSSI.dat SSH_PUBKEY="ssh-ed25519 ..." \
#   ./alpine/build-sd-image.sh ...
#
# Also: MONSDVM_BINARY=file takes a program that is built already, DMRIDS_FILE=file adds
# the public DMR ID list, ALPINE_APKS=folder takes newer packages than those of the Alpine
# release (alpine/fetch-packages.sh gets them).
#
# The image is a plain copy of a card: balenaEtcher, Raspberry Pi Imager and dd write it.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
ALPINE_TAR="${1:-}"
OUT_DIR="${2:-${ROOT_DIR}/dist/sdcard}"
IMG_OUT="${3:-}"
IMG_SIZE_MB="${IMG_SIZE_MB:-256}"

WIFI_SSID="${WIFI_SSID:-}"
WIFI_PSK="${WIFI_PSK:-}"
WPA_CONF="${WPA_CONF:-}"
HOSTNAME="${HOTSPOT_HOSTNAME:-monsdvm}"
CONFIG_FILE="${MONSDVM_CONFIG:-}"
RSSI_FILE="${RSSI_FILE:-}"
DMRIDS_FILE="${DMRIDS_FILE:-}"
ROOT_PASSWORD="${ROOT_PASSWORD:-}"
SSH_PUBKEY="${SSH_PUBKEY:-}"
ALPINE_BRANCH="${ALPINE_BRANCH:-v3.25}"
PERSONAL="${PERSONAL:-}"
BINARY="${MONSDVM_BINARY:-}"
ALPINE_APKS="${ALPINE_APKS:-}"

if [[ -z "${PERSONAL}" ]]; then
  for name in WIFI_SSID WIFI_PSK WPA_CONF HOTSPOT_HOSTNAME MONSDVM_CONFIG RSSI_FILE ROOT_PASSWORD SSH_PUBKEY; do
    if [[ -n "${!name:-}" ]]; then
      echo "Error: ${name} is personal. Set PERSONAL=1 for an image that only you use." >&2
      exit 1
    fi
  done
  if [[ -z "${BINARY}" && ( -z "${MQTT_SERVER:-}" || -z "${UPDATE_SERVER:-}" ) ]]; then
    echo "Error: MQTT_SERVER and UPDATE_SERVER are missing; hotspots with this image could not be updated." >&2
    exit 1
  fi
fi

rm -rf "${OUT_DIR}"
mkdir -p "${OUT_DIR}"
if [[ -n "${BINARY}" ]]; then
  echo "[1/5] Using ${BINARY}..."
else
  echo "[1/5] Building static armv6l MonsDVM binary..."
  make -C "${ROOT_DIR}" build-rpi0 MQTT_SERVER="${MQTT_SERVER:-}" UPDATE_SERVER="${UPDATE_SERVER:-}"
  BINARY="${ROOT_DIR}/dist/monsdvm-linux-armv6"
fi

if [[ -n "${ALPINE_TAR}" && -f "${ALPINE_TAR}" ]]; then
  echo "[2/5] Extracting Alpine RPi armhf tarball into ${OUT_DIR}..."
  tar -xzf "${ALPINE_TAR}" -C "${OUT_DIR}"
else
  echo "[2/5] Skipping Alpine tarball extraction (pass alpine-rpi-*-armhf.tar.gz as arg 1 to include base OS)."
fi

if [[ -n "${ALPINE_APKS}" ]]; then
  [[ -f "${ALPINE_APKS}/armhf/APKINDEX.tar.gz" && -f "${ALPINE_APKS}/.boot_repository" ]] || { echo "Error: no packages in ${ALPINE_APKS}" >&2; exit 1; }
  rm -rf "${OUT_DIR}/apks"
  cp -R "${ALPINE_APKS}" "${OUT_DIR}/apks"
  rm -rf "${OUT_DIR}/apks/tools"
fi

echo "[3/5] Installing Pi Zero W boot configs (usercfg.txt, cmdline.txt) & read-only data..."
cp "${ROOT_DIR}/alpine/usercfg.txt" "${OUT_DIR}/usercfg.txt"
cp "${ROOT_DIR}/alpine/cmdline.txt" "${OUT_DIR}/cmdline.txt"
cp "${ROOT_DIR}/alpine/wifi-example.txt" "${OUT_DIR}/wifi-example.txt"

mkdir -p "${OUT_DIR}/monsdvm"
if [[ -n "${ALPINE_APKS}" ]]; then
  [[ -f "${ALPINE_APKS}/tools/stm32flash.apk" ]] || { echo "Error: no ${ALPINE_APKS}/tools/stm32flash.apk, see fetch-packages.sh" >&2; exit 1; }
  cp "${ALPINE_APKS}/tools/stm32flash.apk" "${OUT_DIR}/monsdvm/stm32flash.apk"
fi
if [[ -n "${DMRIDS_FILE}" && -f "${DMRIDS_FILE}" ]]; then
  cp "${DMRIDS_FILE}" "${OUT_DIR}/monsdvm/DMRIds.dat"
fi

echo "[4/5] Building diskless read-only Alpine overlay (${OUT_DIR}/monsdvm.apkovl.tar.gz)..."
STAGE="$(mktemp -d)"
chmod 0755 "${STAGE}"
trap 'rm -rf "${STAGE}"' EXIT

mkdir -p \
  "${STAGE}/etc/apk/protected_paths.d" \
  "${STAGE}/etc/conf.d" \
  "${STAGE}/etc/init.d" \
  "${STAGE}/etc/lbu" \
  "${STAGE}/etc/local.d" \
  "${STAGE}/etc/monsdvm" \
  "${STAGE}/etc/network" \
  "${STAGE}/etc/runlevels/sysinit" \
  "${STAGE}/etc/runlevels/boot" \
  "${STAGE}/etc/runlevels/default" \
  "${STAGE}/etc/runlevels/shutdown" \
  "${STAGE}/etc/ssh/sshd_config.d" \
  "${STAGE}/etc/wpa_supplicant" \
  "${STAGE}/usr/local/bin" \
  "${STAGE}/var/lib/monsdvm"

echo "${HOSTNAME}" > "${STAGE}/etc/hostname"
cat > "${STAGE}/etc/hosts" <<EOF
127.0.0.1	localhost.localdomain localhost ${HOSTNAME}
::1		localhost localhost.localdomain
EOF

# vc4 is the graphics driver for a monitor. It loads with and without one.
cat > "${STAGE}/etc/modules" <<'EOF'
i2c-dev
vc4
EOF

# Read-only SD card & RAM-only logging to maximize microSD lifespan
cat > "${STAGE}/etc/fstab" <<'EOF'
/dev/mmcblk0p1	/media/mmcblk0p1	vfat	ro,noatime,nodiratime	0 0
tmpfs		/tmp			tmpfs	nosuid,nodev,size=32M	0 0
tmpfs		/var/log		tmpfs	nosuid,nodev,size=16M	0 0
EOF

cat > "${STAGE}/etc/conf.d/syslog" <<'EOF'
# Keep all system logs in a 256 KB RAM ring buffer (`logread`) - zero SD card writes
SYSLOGD_OPTS="-t -C256"
EOF

cat > "${STAGE}/etc/lbu/lbu.conf" <<'EOF'
LBU_MEDIA=mmcblk0p1
LBU_BACKUPDIR=/media/mmcblk0p1
EOF

cat > "${STAGE}/etc/lbu/include" <<'EOF'
usr/local/bin/monsdvm
etc/init.d/monsdvm
etc/monsdvm
etc/wpa_supplicant
EOF

# apk backs up only symlinks from etc/init.d, so the service script must be listed
# or the first `lbu commit` drops it and the service is gone after a reboot.
cat > "${STAGE}/etc/apk/protected_paths.d/lbu.list" <<'EOF'
+usr/local/bin/monsdvm
+etc/init.d/monsdvm
+etc/monsdvm
+etc/wpa_supplicant
EOF

# APK world & repositories: every package in world is bundled in apks/armhf/ for 100% offline first boot
cat > "${STAGE}/etc/apk/world" <<'EOF'
alpine-base
ca-certificates-bundle
chrony
chrony-openrc
dhcpcd
dhcpcd-openrc
doas
ifupdown-ng-wifi
iw
openssh-server
openssh-server-common-openrc
wpa_supplicant
wpa_supplicant-openrc
EOF

# The boot finds the packages on the card without this file (alpine/fetch-packages.sh).
cat > "${STAGE}/etc/apk/repositories" <<EOF
https://dl-cdn.alpinelinux.org/alpine/${ALPINE_BRANCH}/main
https://dl-cdn.alpinelinux.org/alpine/${ALPINE_BRANCH}/community
EOF

# MonsDVM binary, config, RSSI table, and OpenRC service
cp "${BINARY}" "${STAGE}/usr/local/bin/monsdvm"
chmod 0755 "${STAGE}/usr/local/bin/monsdvm"

if [[ -n "${CONFIG_FILE}" ]]; then
  cp "${CONFIG_FILE}" "${STAGE}/etc/monsdvm/monsdvm.json"
else
  (cd "${ROOT_DIR}" && go run ./cmd/checkimage config "${STAGE}/etc/monsdvm/monsdvm.json")
fi
chmod 0600 "${STAGE}/etc/monsdvm/monsdvm.json"

if [[ -n "${RSSI_FILE}" && -f "${RSSI_FILE}" ]]; then
  cp "${RSSI_FILE}" "${STAGE}/etc/monsdvm/RSSI.dat"
  chmod 0644 "${STAGE}/etc/monsdvm/RSSI.dat"
fi

cp "${ROOT_DIR}/alpine/init.d/monsdvm" "${STAGE}/etc/init.d/monsdvm"
chmod 0755 "${STAGE}/etc/init.d/monsdvm"

# Network & wpa_supplicant configuration
cat > "${STAGE}/etc/network/interfaces" <<'EOF'
auto lo
iface lo inet loopback

# dhcpcd runs as its own service; "inet dhcp" here would start a second client
auto wlan0
iface wlan0 inet manual
EOF

# Identify to the router by MAC address (clientid). The stock "duid" is built from
# the boot time, which varies on a Pi without a clock, so the IP would change.
cat > "${STAGE}/etc/dhcpcd.conf" <<'EOF'
hostname
clientid
persistent
vendorclassid
option domain_name_servers, domain_name, domain_search
option static_routes, classless_static_routes
option interface_mtu
option host_name
require dhcp_server_identifier
slaac private
EOF

cat > "${STAGE}/etc/conf.d/wpa_supplicant" <<'EOF'
wpa_supplicant_if="wlan0"
wpa_supplicant_args="-Dnl80211,wext"
wpa_supplicant_dbus="no"
EOF

if [[ -n "${WPA_CONF}" && -f "${WPA_CONF}" ]]; then
  # Normalize Debian/Pi-Star `GROUP=netdev` ctrl_interface for Alpine Linux
  sed 's|^ctrl_interface=.*|ctrl_interface=/var/run/wpa_supplicant|' "${WPA_CONF}" > "${STAGE}/etc/wpa_supplicant/wpa_supplicant.conf"
  chmod 0600 "${STAGE}/etc/wpa_supplicant/wpa_supplicant.conf"
elif [[ -n "${WIFI_SSID}" ]]; then
  cat > "${STAGE}/etc/wpa_supplicant/wpa_supplicant.conf" <<EOF
ctrl_interface=/var/run/wpa_supplicant
ap_scan=1
update_config=1
country=US

network={
    ssid="${WIFI_SSID}"
    psk="${WIFI_PSK}"
}
EOF
  chmod 0600 "${STAGE}/etc/wpa_supplicant/wpa_supplicant.conf"
else
  # Without this file wpa_supplicant does not start, and the setup page could not list
  # the networks nearby.
  cat > "${STAGE}/etc/wpa_supplicant/wpa_supplicant.conf" <<'EOF'
ctrl_interface=/var/run/wpa_supplicant
ap_scan=1
update_config=1
country=US
EOF
  chmod 0600 "${STAGE}/etc/wpa_supplicant/wpa_supplicant.conf"
fi

# Without ROOT_PASSWORD nobody can log in with a password ("*").
ROOT_HASH="*"
if [[ -n "${ROOT_PASSWORD}" ]]; then
  ROOT_HASH="$(printf '%s\n' "${ROOT_PASSWORD}" | openssl passwd -6 -stdin)"
fi
cat > "${STAGE}/etc/shadow" <<EOF
root:${ROOT_HASH}:19700:0:99999:7:::
bin:!::0:::::
daemon:!::0:::::
lp:!::0:::::
sync:!::0:::::
shutdown:!::0:::::
halt:!::0:::::
mail:!::0:::::
news:!::0:::::
uucp:!::0:::::
cron:!::0:::::
ftp:!::0:::::
sshd:!::0:::::
games:!::0:::::
ntp:!::0:::::
guest:!::0:::::
nobody:!::0:::::
EOF
chmod 0640 "${STAGE}/etc/shadow"

# SSH is off. It starts with a public key in ssh-key.txt on the SD card, and stops working
# when that file is gone. Every hotspot makes its own host keys at the first start.
cat > "${STAGE}/etc/ssh/sshd_config.d/monsdvm.conf" <<'EOF'
PermitRootLogin prohibit-password
PasswordAuthentication no
KbdInteractiveAuthentication no
EOF
cp "${ROOT_DIR}/alpine/ssh-key.start" "${STAGE}/etc/local.d/20-monsdvm-ssh.start"
chmod 0755 "${STAGE}/etc/local.d/20-monsdvm-ssh.start"
if [[ -n "${SSH_PUBKEY}" ]]; then
  echo "${SSH_PUBKEY}" > "${OUT_DIR}/ssh-key.txt"
fi
if [[ -n "${ROOT_PASSWORD}" ]]; then
  echo "PermitRootLogin yes" > "${STAGE}/etc/ssh/sshd_config.d/monsdvm.conf"
  ln -sf /etc/init.d/sshd "${STAGE}/etc/runlevels/default/sshd"
fi

# stm32flash writes the firmware of the radio board. Its package is on the card, so it works
# without internet. It is unpacked at every start and not installed: it is from another
# repository than the rest, and a package that the start cannot find does not belong into world.
cat > "${STAGE}/etc/local.d/10-monsdvm-tools.start" <<'EOF'
#!/bin/sh
p=/media/mmcblk0p1/monsdvm/stm32flash.apk
[ -f "$p" ] && [ ! -x /usr/bin/stm32flash ] || exit 0
apk verify -q "$p" && tar -xzf "$p" -C / usr/bin/stm32flash
EOF
chmod 0755 "${STAGE}/etc/local.d/10-monsdvm-tools.start"

# Complete Alpine 3.25 OpenRC runlevels (critical for modloop/brcmfmac/i2c-dev/ttyAMA0)
for svc in devfs dmesg hwdrivers mdev modloop; do
  ln -sf "/etc/init.d/${svc}" "${STAGE}/etc/runlevels/sysinit/${svc}"
done
for svc in bootmisc hostname localmount modules networking seedrng swclock sysctl syslog wpa_supplicant; do
  ln -sf "/etc/init.d/${svc}" "${STAGE}/etc/runlevels/boot/${svc}"
done
for svc in chronyd dhcpcd local monsdvm; do
  ln -sf "/etc/init.d/${svc}" "${STAGE}/etc/runlevels/default/${svc}"
done
for svc in killprocs mount-ro savecache; do
  ln -sf "/etc/init.d/${svc}" "${STAGE}/etc/runlevels/shutdown/${svc}"
done

# Pack apkovl cleanly (COPYFILE_DISABLE=1 avoids macOS ._ AppleDouble metadata files!)
# and leave out the name and the extended attributes of whoever builds the image.
COPYFILE_DISABLE=1 tar --no-xattrs --uid 0 --gid 0 --uname root --gname root -czf "${OUT_DIR}/monsdvm.apkovl.tar.gz" -C "${STAGE}" .
ls -lh "${OUT_DIR}/monsdvm.apkovl.tar.gz"

if [[ -n "${PERSONAL}" ]]; then
  echo "This is a PERSONAL image with your settings. Do not give it to anyone."
else
  (cd "${ROOT_DIR}" && go run ./cmd/checkimage check "$(cd "${OUT_DIR}" && pwd)")
fi

if [[ -n "${IMG_OUT}" ]]; then
  echo "[5/5] Creating bootable ${IMG_SIZE_MB}MB MBR+FAT32 SD card image: ${IMG_OUT}..."
  if [[ "$(uname -s)" != "Darwin" ]]; then
    echo "Error: raw .img creation in this script uses macOS hdiutil/newfs_msdos. Copy ${OUT_DIR}/* to a FAT32 SD card manually on Linux." >&2
    exit 1
  fi
  rm -f "${IMG_OUT}" "${IMG_OUT}.dmg"
  # Create a raw disk image with MBR partition table & single bootable FAT32 LBA partition
  dd if=/dev/zero of="${IMG_OUT}" bs=1m count="${IMG_SIZE_MB}" status=none
  DEV="$(hdiutil attach -imagekey diskimage-class=CRawDiskImage -nomount "${IMG_OUT}" | awk 'NR==1{print $1}')"
  cleanup_dev() {
    hdiutil detach "${DEV}" -force >/dev/null 2>&1 || true
  }
  trap 'cleanup_dev; rm -rf "${STAGE}"' EXIT

  diskutil partitionDisk "${DEV}" MBR "MS-DOS FAT32" MONSDVM 100% >/dev/null
  # Wait briefly for mount point
  MNT="$(diskutil info "${DEV}s1" | awk -F': *' '/Mount Point:/{print $2}')"
  if [[ -z "${MNT}" ]]; then
    diskutil mount "${DEV}s1" >/dev/null
    MNT="$(diskutil info "${DEV}s1" | awk -F': *' '/Mount Point:/{print $2}')"
  fi
  echo "Copying SD card filesystem into ${MNT}..."
  COPYFILE_DISABLE=1 cp -R "${OUT_DIR}/." "${MNT}/"
  # macOS writes a "._" file for each file on FAT32
  [[ "${MNT}" == /Volumes/* ]] && find "${MNT}" -name '._*' -type f -delete
  # Remove any macOS Finder/Spotlight clutter from FAT32 image
  rm -rf "${MNT}/.Spotlight-V100" "${MNT}/.fseventsd" "${MNT}/.Trashes" "${MNT}"/._* 2>/dev/null || true
  sync
  hdiutil detach "${DEV}" >/dev/null
  trap 'rm -rf "${STAGE}"' EXIT
  ls -lh "${IMG_OUT}"
  echo "Ready to flash! Write ${IMG_OUT} to a microSD card with Raspberry Pi Imager, Balena Etcher, or dd."
else
  echo "[5/5] Done! Copy contents of ${OUT_DIR} to a FAT32-formatted microSD card (or pass a 3rd arg for a .img file)."
fi
