#!/bin/sh
# install.sh: install pw for this OS and chip into ~/.local/bin, no sudo. Run twice, it changes
# nothing the second time.
#
# Today, build from source: there is no release yet.
#
#   PW_FROM_SOURCE=1 sh install.sh     build pw and the town's image from a checkout (needs Docker;
#                                      Go is used when present). PW_SRC=<checkout>, else a clone.
#
# Once a release exists, it can also download one, checksum verified:
#
#   sh install.sh                      the latest release
#   PW_VERSION=v0.1.0 sh install.sh    a given release
#
# Linux and macOS alike; the only difference is the checksum tool (sha256sum or shasum -a 256).
set -eu
REPO=asitha-w/pw-town
BIN=${PW_BIN:-$HOME/.local/bin}
say() { printf 'install.sh: %s\n' "$*"; }
die() { say "$*" >&2; exit 1; }

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in darwin|linux) ;; *) die "pw-town runs on macOS and Linux, not $os" ;; esac
arch=$(uname -m)
case "$arch" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) die "unsupported chip $arch" ;; esac
mkdir -p "$BIN"

sha() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }

onpath() {
	case ":$PATH:" in *":$BIN:"*) ;; *)
		say "$BIN is not on your PATH. Add it, e.g.: echo 'export PATH=\"$BIN:\$PATH\"' >> ~/.zshrc (bash: ~/.bashrc)" ;;
	esac
}

if [ "${PW_FROM_SOURCE:-}" = 1 ]; then
	command -v docker >/dev/null 2>&1 || die "PW_FROM_SOURCE needs Docker; run pw doctor's advice for your OS"
	src=${PW_SRC:-}
	if [ -z "$src" ]; then
		src=$HOME/.cache/pw-town/src
		if [ -d "$src/.git" ]; then git -C "$src" pull -q --ff-only; else
			mkdir -p "$(dirname "$src")"
			if command -v gh >/dev/null 2>&1; then gh repo clone "$REPO" "$src" -- -q; else git clone -q "https://github.com/$REPO" "$src"; fi
		fi
	fi
	commit=$(git -C "$src" rev-parse --short HEAD)
	if [ -x "$BIN/pw" ] && "$BIN/pw" version 2>/dev/null | grep -q "commit $commit"; then
		say "pw at $commit is already installed in $BIN"
	else
		make -C "$src" build >/dev/null 2>&1 || die "build failed: run make -C $src build to see why"
		install -m 755 "$src/bin/pw" "$BIN/pw.new" && mv "$BIN/pw.new" "$BIN/pw"
		say "built pw at $commit into $BIN/pw"
	fi
	if docker image inspect pw-town:dev >/dev/null 2>&1 && [ "$(docker image inspect -f '{{index .Config.Labels "commit"}}' pw-town:dev 2>/dev/null)" = "$commit" ]; then
		say "image pw-town:dev at $commit is already built"
	else
		make -C "$src" image >/dev/null 2>&1 || die "image build failed: run make -C $src image to see why"
		say "built image pw-town:dev at $commit"
	fi
	onpath
	exit 0
fi

ver=${PW_VERSION:-latest}
asset="pw-$os-$arch"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fetch() { # fetch <file>: public download, else gh (the repository may be private)
	if [ "$ver" = latest ]; then url="https://github.com/$REPO/releases/latest/download/$1"
	else url="https://github.com/$REPO/releases/download/$ver/$1"; fi
	curl -fsSL -o "$tmp/$1" "$url" 2>/dev/null && return 0
	command -v gh >/dev/null 2>&1 || return 1
	if [ "$ver" = latest ]; then gh release download -R "$REPO" -p "$1" -D "$tmp" --clobber >/dev/null 2>&1
	else gh release download "$ver" -R "$REPO" -p "$1" -D "$tmp" --clobber >/dev/null 2>&1; fi
}
fetch checksums.txt || die "no release found ($ver). If the repository is private, log in with gh, or use PW_FROM_SOURCE=1"
want=$(grep " $asset\$" "$tmp/checksums.txt" | cut -d' ' -f1)
[ -n "$want" ] || die "the release has no $asset"
if [ -x "$BIN/pw" ] && [ "$(sha "$BIN/pw")" = "$want" ]; then
	say "pw ($asset, $ver) is already installed in $BIN"
	onpath
	exit 0
fi
fetch "$asset" || die "could not download $asset"
[ "$(sha "$tmp/$asset")" = "$want" ] || die "checksum mismatch for $asset: not installed"
install -m 755 "$tmp/$asset" "$BIN/pw.new" && mv "$BIN/pw.new" "$BIN/pw"
say "installed $("$BIN/pw" version) into $BIN"
onpath
