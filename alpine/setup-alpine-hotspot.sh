#!/bin/sh
# MonsDVM Alpine Linux Raspberry Pi Zero W Provisioning Script
# Run as root on Alpine Linux (armhf / armv6l) after initial boot.
set -eu

echo "=== MonsDVM Alpine Linux Hotspot Setup ==="

# 1. Load & persist I2C kernel module for OLED
modprobe i2c-dev || true
grep -qxF "i2c-dev" /etc/modules 2>/dev/null || echo "i2c-dev" >> /etc/modules

# 2. Ensure serial getty is disabled on ttyAMA0 (exclusive to MMDVM Hat)
if [ -f /etc/inittab ]; then
	sed -i '/ttyAMA0/s/^/#/' /etc/inittab
	sed -i '/ttyS0/s/^/#/' /etc/inittab
	kill -HUP 1 2>/dev/null || true
fi

# 3. Install minimal runtime helpers (CA certs, NTP, I2C tools, Wi-Fi CLI, STM32 flasher)
apk add --no-cache ca-certificates tzdata i2c-tools chrony wpa_supplicant iw stm32flash || true
rc-update add chronyd default 2>/dev/null || true

# 4. Create directories & default config if missing
mkdir -p /etc/monsdvm /var/lib/monsdvm /usr/local/bin

if [ ! -f /etc/monsdvm/monsdvm.json ]; then
	echo "Note: Copy your monsdvm.json to /etc/monsdvm/monsdvm.json"
	echo "      (or run: monsdvm -import-mmdvm /etc/mmdvmhost -import-dmrgw /etc/dmrgateway -write-config /etc/monsdvm/monsdvm.json)"
fi

# 5. Configure RAM-only logging & read-only SD card protection
mkdir -p /etc/conf.d /etc/lbu
cat > /etc/conf.d/syslog <<'EOF'
SYSLOGD_OPTS="-t -C256"
EOF
rc-service syslog restart 2>/dev/null || true

# 6. Install OpenRC service
if [ -f ./init.d/monsdvm ]; then
	install -m 0755 ./init.d/monsdvm /etc/init.d/monsdvm
	rc-update add monsdvm default
fi

# 7. Persist into Alpine LBU overlay (diskless RAM mode - SD card stays mounted RO!)
if command -v lbu >/dev/null 2>&1; then
	lbu include /usr/local/bin/monsdvm
	lbu include /etc/init.d/monsdvm
	lbu include /etc/monsdvm
	lbu include /var/lib/monsdvm
	echo "Run 'mount -o remount,rw /media/mmcblk0p1 && lbu commit -d && mount -o remount,ro /media/mmcblk0p1' after copying binary & config."
fi

echo "=== Setup complete! Start with: rc-service monsdvm start ==="
