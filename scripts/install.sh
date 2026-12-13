#!/bin/sh
set -eu

repo="${LIPSTICK_REPOSITORY:-narcilee7/lipstick}"
install_dir="${LIPSTICK_INSTALL_DIR:-${HOME}/.local/bin}"
requested="${1:-${LIPSTICK_VERSION:-}}"

for tool in curl tar awk mktemp install uname; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		printf 'lipstick installer: %s is required\n' "$tool" >&2
		exit 1
	fi
done

case "$(uname -s)" in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*)
		printf 'lipstick installer: unsupported operating system: %s\n' "$(uname -s)" >&2
		exit 1
		;;
esac

case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*)
		printf 'lipstick installer: unsupported architecture: %s\n' "$(uname -m)" >&2
		exit 1
		;;
esac

download() {
	curl --proto '=https' --tlsv1.2 -fSL --retry 3 "$1" -o "$2"
}

if [ -z "$requested" ]; then
	latest_url=$(curl --proto '=https' --tlsv1.2 -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${repo}/releases/latest")
	latest_url=${latest_url%/}
	requested=${latest_url##*/}
fi

case "$requested" in
	v*) version=${requested#v} ;;
	*) version=$requested ;;
esac
case "$version" in
	'' | *[!0-9A-Za-z.+-]*)
		printf 'lipstick installer: invalid version: %s\n' "$version" >&2
		exit 1
		;;
esac

tag="v${version}"
asset="lipstick_${version}_${os}_${arch}.tar.gz"
base_url="https://github.com/${repo}/releases/download/${tag}"
tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/lipstick.XXXXXX")
trap 'rm -rf "$tmp_dir"' EXIT
trap 'exit 1' HUP INT TERM

printf 'Downloading lipstick %s for %s/%s...\n' "$version" "$os" "$arch"
download "${base_url}/${asset}" "${tmp_dir}/${asset}"
download "${base_url}/checksums.txt" "${tmp_dir}/checksums.txt"

expected=$(awk -v file="$asset" '$2 == file { print $1; exit }' "${tmp_dir}/checksums.txt")
if [ -z "$expected" ]; then
	printf 'lipstick installer: checksums.txt has no entry for %s\n' "$asset" >&2
	exit 1
fi
if command -v shasum >/dev/null 2>&1; then
	actual=$(shasum -a 256 "${tmp_dir}/${asset}" | awk '{ print $1 }')
elif command -v sha256sum >/dev/null 2>&1; then
	actual=$(sha256sum "${tmp_dir}/${asset}" | awk '{ print $1 }')
else
	printf 'lipstick installer: shasum or sha256sum is required\n' >&2
	exit 1
fi
if [ "$actual" != "$expected" ]; then
	printf 'lipstick installer: checksum mismatch for %s\n' "$asset" >&2
	exit 1
fi

tar -xzf "${tmp_dir}/${asset}" -C "$tmp_dir" lipstick
mkdir -p "$install_dir"
install -m 0755 "${tmp_dir}/lipstick" "${install_dir}/lipstick"

printf 'Installed %s\n' "${install_dir}/lipstick"
"${install_dir}/lipstick" version
case ":${PATH}:" in
	*":${install_dir}:"*) ;;
	*) printf 'Add %s to PATH to run lipstick from any directory.\n' "$install_dir" ;;
esac
