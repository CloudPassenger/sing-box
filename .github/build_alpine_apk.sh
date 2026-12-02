#!/usr/bin/env bash

set -e -o pipefail

prepare_apk_root() {
  # apk mkpkg resolves owner/group names through --root/etc/{passwd,group}.
  APK_ROOT_DIR=$(mktemp -d)
  mkdir -p "$APK_ROOT_DIR/etc"
  cat > "$APK_ROOT_DIR/etc/passwd" <<EOF
root:x:$(id -u):$(id -g):root:/root:/sbin/nologin
EOF
  cat > "$APK_ROOT_DIR/etc/group" <<EOF
root:x:$(id -g):root
EOF
}

ARCHITECTURE="$1"
VERSION="$2"
BINARY_PATH="$3"
OUTPUT_PATH="$4"

if [ -z "$ARCHITECTURE" ] || [ -z "$VERSION" ] || [ -z "$BINARY_PATH" ] || [ -z "$OUTPUT_PATH" ]; then
	echo "Usage: $0 <architecture> <version> <binary_path> <output_path>"
	exit 1
fi

PROJECT=$(
	cd "$(dirname "$0")/.."
	pwd
)

get_git_timestamp() {
	if git -C "$PROJECT" rev-parse --git-dir >/dev/null 2>&1; then
		git -C "$PROJECT" log -1 --format=%cd --date=format:%Y%m%d%H%M%S
	else
		date -u +%Y%m%d%H%M%S
	fi
}

# Alpine compares the _p payload numerically, so the fork version is packed into
# a fixed width. The trailing group carries the fork pre-release counter and uses
# 999 for a final release, which keeps beta.1 < beta.2 < release.
normalize_patch_suffix() {
	local version="$1"
	local core="${version%%-*}"
	local prerelease=""
	if [[ "$version" == *-* ]]; then
		prerelease="${version#*-}"
	fi
	local major minor patch extra
	IFS='.' read -r major minor patch extra <<<"$core"
	: "${major:=0}" "${minor:=0}" "${patch:=0}"
	local counter=999
	if [[ -n "$prerelease" ]]; then
		if [[ "$prerelease" =~ ^[a-z]+\.([0-9]+)$ ]]; then
			counter="${BASH_REMATCH[1]}"
		else
			counter=0
		fi
	fi
	printf '%03d%03d%03d%03d' "$major" "$minor" "$patch" "$counter"
}

to_apk_version() {
	local version="$1"
	# The upstream half may itself be a pre-release, as in
	# 1.14.0-beta.17-superpower-0.3.0-beta.1, and Alpine accepts one pre-release
	# suffix followed by _p in exactly that order. Snapshot builds after a fork
	# release append the short commit, which becomes a trailing _git suffix.
	if [[ "$version" =~ ^([0-9]+(\.[0-9]+)*(-[a-z]+\.[0-9]+)?)-superpower-([0-9]+\.[0-9]+\.[0-9]+(-[a-z]+\.[0-9]+)?)(-[0-9a-f]+)?$ ]]; then
		local upstream_version="${BASH_REMATCH[1]}"
		local fork_version="${BASH_REMATCH[4]}"
		local snapshot=""
		if [[ -n "${BASH_REMATCH[6]}" ]]; then
			snapshot="_git$(get_git_timestamp)"
		fi
		upstream_version=$(echo "$upstream_version" | sed -E 's/-([a-z]+)\.([0-9]+)/_\1\2/')
		echo "${upstream_version}_p$(normalize_patch_suffix "$fork_version")${snapshot}-r0"
		return
	fi
	# Snapshot builds off a branch carry the short commit instead of a fork
	# version, and their upstream half may be a pre-release too.
	if [[ "$version" =~ ^([0-9]+(\.[0-9]+)*(-[a-z]+\.[0-9]+)?)-superpower(-testing)?-[0-9a-f]+$ ]]; then
		local upstream_version="${BASH_REMATCH[1]}"
		upstream_version=$(echo "$upstream_version" | sed -E 's/-([a-z]+)\.([0-9]+)/_\1\2/')
		echo "${upstream_version}_git$(get_git_timestamp)-r0"
		return
	fi
	if [[ "$version" =~ ^([0-9]+(\.[0-9]+)*(-[a-z]+\.[0-9]+)?)-([0-9a-f]+)$ ]]; then
		local upstream_version="${BASH_REMATCH[1]}"
		upstream_version=$(echo "$upstream_version" | sed -E 's/-([a-z]+)\.([0-9]+)/_\1\2/')
		echo "${upstream_version}_git$(get_git_timestamp)-r0"
		return
	fi
	local apk_version
	apk_version=$(echo "$version" | sed -E 's/-([a-z]+)\.([0-9]+)/_\1\2/')
	apk_version=$(echo "$apk_version" | tr '-' '_')
	echo "${apk_version}-r0"
}

# Convert version to APK format using Alpine-compatible suffixes:
#   1.13.0-beta.8                          -> 1.13.0_beta8-r0
#   1.13.0-rc.3                            -> 1.13.0_rc3-r0
#   1.13.6-superpower-0.1.0                -> 1.13.6_p000001000999-r0
#   1.14.0-beta.17-superpower-0.3.0-beta.1 -> 1.14.0_beta17_p000003000001-r0
#   1.14.7-superpower-0.5.0-b821e610       -> 1.14.7_p000005000999_git20261202130000-r0
#   1.13.6-superpower-bc1d840d             -> 1.13.6_git20260409123456-r0
#   1.13.0                                 -> 1.13.0-r0
APK_VERSION=$(to_apk_version "$VERSION")

ROOT_DIR=$(mktemp -d)
prepare_apk_root
trap 'rm -rf "$ROOT_DIR" "$APK_ROOT_DIR"' EXIT

# Binary
install -Dm755 "$BINARY_PATH" "$ROOT_DIR/usr/bin/sing-box"

# Config files
install -Dm644 "$PROJECT/release/config/config.json" "$ROOT_DIR/etc/sing-box/config.json"
install -Dm755 "$PROJECT/release/config/sing-box.initd" "$ROOT_DIR/etc/init.d/sing-box"
install -Dm644 "$PROJECT/release/config/sing-box.confd" "$ROOT_DIR/etc/conf.d/sing-box"

# Service files
install -Dm644 "$PROJECT/release/config/sing-box.service" "$ROOT_DIR/usr/lib/systemd/system/sing-box.service"
install -Dm644 "$PROJECT/release/config/sing-box@.service" "$ROOT_DIR/usr/lib/systemd/system/sing-box@.service"

# Completions
install -Dm644 "$PROJECT/release/completions/sing-box.bash" "$ROOT_DIR/usr/share/bash-completion/completions/sing-box.bash"
install -Dm644 "$PROJECT/release/completions/sing-box.fish" "$ROOT_DIR/usr/share/fish/vendor_completions.d/sing-box.fish"
install -Dm644 "$PROJECT/release/completions/sing-box.zsh" "$ROOT_DIR/usr/share/zsh/site-functions/_sing-box"

# License
install -Dm644 "$PROJECT/LICENSE" "$ROOT_DIR/usr/share/licenses/sing-box/LICENSE"

# APK metadata
PACKAGES_DIR="$ROOT_DIR/lib/apk/packages"
mkdir -p "$PACKAGES_DIR"

# .conffiles
cat >"$PACKAGES_DIR/.conffiles" <<'EOF'
/etc/conf.d/sing-box
/etc/init.d/sing-box
/etc/sing-box/config.json
EOF

# .conffiles_static (sha256 checksums)
while IFS= read -r conffile; do
	sha256=$(sha256sum "$ROOT_DIR$conffile" | cut -d' ' -f1)
	echo "$conffile $sha256"
done <"$PACKAGES_DIR/.conffiles" >"$PACKAGES_DIR/.conffiles_static"

# .list (all files, excluding lib/apk/packages/ metadata)
(cd "$ROOT_DIR" && find . -type f -o -type l) |
	sed 's|^\./|/|' |
	grep -v '^/lib/apk/packages/' |
	sort >"$PACKAGES_DIR/.list"

# Build APK
apk --root "$APK_ROOT_DIR" mkpkg \
  --info "name:sing-box" \
  --info "version:${APK_VERSION}" \
  --info "description:The universal proxy platform." \
  --info "arch:${ARCHITECTURE}" \
  --info "license:GPL-3.0-or-later with name use or association addition" \
  --info "origin:sing-box" \
  --info "url:https://sing-box.sagernet.org/" \
  --info "maintainer:nekohasekai <contact-git@sekai.icu>" \
  --files "$ROOT_DIR" \
  --output "$OUTPUT_PATH"
