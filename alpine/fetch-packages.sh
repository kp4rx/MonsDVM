#!/usr/bin/env bash
# Get the current Alpine packages for the SD card image, so that new hotspots do not
# start with the older ones of the Alpine release. Needs Docker.
#
#   ./alpine/fetch-packages.sh dist/apks      then build with ALPINE_APKS=dist/apks
#
# The index is Alpine's own, with its signature. It also lists packages that are not on
# the card, so /etc/apk/repositories of the image must not name the card (the boot finds
# it by itself). At the end the script installs everything without a network, as the boot does.
set -euo pipefail

OUT="${1:?folder for the packages}"
BRANCH="${ALPINE_BRANCH:-v3.25}"
WORLD="$(sed -n '/etc\/apk\/world/,/^EOF/p' "$(dirname "$0")/build-sd-image.sh" | grep -E '^[a-z][a-z0-9_-]*$' | tr '\n' ' ')"
[[ "${WORLD}" == *wpa_supplicant* ]] || { echo "Error: no list of packages in build-sd-image.sh" >&2; exit 1; }
if [[ -e "${OUT}" ]]; then
  echo "Error: ${OUT} exists already. Choose a new folder." >&2
  exit 1
fi
mkdir -p "${OUT}/armhf" "${OUT}/tools"
touch "${OUT}/.boot_repository"
OUT="$(cd "${OUT}" && pwd)"

# openssl: the boot adds it to check the signature of the kernel modules.
docker run --rm --platform linux/arm/v6 -v "${OUT}/armhf:/out" -v "${OUT}/tools:/tools" "alpine:${BRANCH#v}" sh -euc '
  repo=https://dl-cdn.alpinelinux.org/alpine/$1/main
  community=https://dl-cdn.alpinelinux.org/alpine/$1/community; shift
  wget -qO /out/APKINDEX.tar.gz "$repo/armhf/APKINDEX.tar.gz"
  echo "$repo" > /etc/apk/repositories
  apk update -q
  mkdir /new
  apk add -q --root /new --initdb --keys-dir /etc/apk/keys --repositories-file /etc/apk/repositories --no-scripts "$@"
  cd /out
  apk fetch -q $(apk info --root /new)
  apk verify -q ./*.apk
  # not part of the boot repository, see build-sd-image.sh
  apk fetch -q --repository "$community" --stdout stm32flash > /tools/stm32flash.apk
  apk verify -q /tools/stm32flash.apk' sh "${BRANCH}" ${WORLD} openssl

docker run --rm --network none --platform linux/arm/v6 -v "${OUT}:/card/apks:ro" "alpine:${BRANCH#v}" sh -euc '
  mkdir -p /new/etc/apk
  cp -a /etc/apk/keys /new/etc/apk/
  apk add -q --root /new --initdb --repositories-file /dev/null --repository /card/apks --no-network --no-scripts "$@"
  echo "$(apk info --root /new | wc -l) packages, all install without a network"' sh ${WORLD} openssl
