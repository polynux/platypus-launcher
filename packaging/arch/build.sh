#!/usr/bin/env bash
# `bun run package:arch`: builds the Arch package from the tar.gz that
# `bun run package` left in packaging/dist, in a clean Arch container (rootless
# podman, nothing installed on this machine). It updates the checksums in
# PKGBUILD, fails on any namcap error, then installs the package with only its
# own dependencies and runs the smoke test on it as a plain user. The AppImage
# goes through it too: here the sandbox works, unlike on an Ubuntu build machine.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)

if [ "${1:-}" != --inside ]; then
  version=$(sed -n 's/^pkgver=//p' "$here/PKGBUILD")
  tarball=$repo/packaging/dist/Platypus-$version-x64.tar.gz
  [ -f "$tarball" ] || { echo "$tarball is missing: run \`bun run package\` first" >&2; exit 1; }
  out=$(mktemp -d)
  trap 'rm -rf "$out"' EXIT
  # seccomp: podman's default filter blocks the user namespaces Chromium's
  # sandbox makes, which a real Arch system allows.
  podman run --rm --security-opt seccomp=unconfined -v "$repo:/repo:ro" -v "$out:/out" \
    docker.io/library/archlinux:base-devel bash /repo/packaging/arch/build.sh --inside
  cp "$out/PKGBUILD" "$here/"
  mv "$out"/*.pkg.tar.zst "$repo/packaging/dist/"
  echo "» in packaging/dist: $(cd "$repo/packaging/dist" && ls -- *.pkg.tar.zst)"
  exit
fi

pacman -Syu --noconfirm --noprogressbar --needed namcap pacman-contrib >/dev/null
useradd -m builder
work=/home/builder/pkg
install -d -o builder "$work"
cd "$work"
version=$(sed -n 's/^pkgver=//p' "$here/PKGBUILD")
# makepkg takes a source it finds next to PKGBUILD instead of downloading it.
install -o builder -m644 "$here/PKGBUILD" "$here"/*.desktop "$repo/packaging/dist/Platypus-$version-x64.tar.gz" .
as() { runuser -u builder -- "$@"; }

echo '» makepkg'
as updpkgsums
# --nodeps: the package only copies files; pacman -U below resolves depends.
as makepkg --nodeps --noconfirm

echo '» installing the package with its dependencies'
pacman -U --noconfirm --noprogressbar ./*.pkg.tar.zst >/dev/null

echo '» namcap'
namcap PKGBUILD ./*.pkg.tar.zst | tee namcap.log
if grep -q ' E: ' namcap.log; then echo 'namcap reports errors' >&2; exit 1; fi

echo '» smoke test'
pacman -S --noconfirm --noprogressbar --needed nodejs xorg-server-xvfb >/dev/null
as node "$repo/apps/desktop/scripts/smoke.mjs" /usr/bin/platypus
as node "$repo/apps/desktop/scripts/smoke.mjs"

cp PKGBUILD ./*.pkg.tar.zst /out/
