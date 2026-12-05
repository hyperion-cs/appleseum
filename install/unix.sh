#!/bin/sh

# Keep the body together so a streamed download is parsed before installation starts.
main() {
  set -eu

  repo=hyperion-cs/appleseum
  releases_url=https://github.com/$repo/releases
  release_type=${APPLESEUM_RELEASE_TYPE:-prod}
  fail() { printf '%s\n' "$*" >&2; exit 1; }
  download() {
    case "$downloader" in
      curl) curl -fsSL --retry 3 -o "$2" "$1" ;;
      wget) wget -q -O "$2" "$1" ;;
    esac
  }
  sha256() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi
  }

  case "$release_type" in
    prod|dev) ;;
    *) fail 'APPLESEUM_RELEASE_TYPE must be prod or dev' ;;
  esac

  find_dev_tag() {
    command -v jq >/dev/null 2>&1 || fail 'Installing a dev release requires jq'
    page=1
    while :; do
      download "https://api.github.com/repos/$repo/releases?per_page=100&page=$page" "$tmp_dir/page.json" ||
        fail 'Could not list dev releases'
      count=$(jq -e 'arrays | length' "$tmp_dir/page.json") || fail 'Invalid GitHub release list'
      { cat "$tmp_dir/page.json" && printf '\n'; } >> "$tmp_dir/releases.json" ||
        fail 'Could not save the GitHub release list'
      [ "$count" -eq 100 ] || break
      page=$((page + 1))
    done

    jq -rs --arg target "$target" '
      def has_asset($name): any(.assets[]?; .name == $name and .state == "uploaded");
      [ .[][]
        | select(.draft == false and .prerelease == true and .published_at != null)
        | select(.tag_name | test("^appleseum-dev-v[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$"))
        | ((.tag_name | sub("^appleseum-dev-"; "appleseum-")) + "-\($target).tar.gz") as $archive
        | select(has_asset("SHA256SUMS") and has_asset($archive))
      ]
      | max_by([.published_at, .id]) | .tag_name // empty
    ' "$tmp_dir/releases.json"
  }

  kernel=$(uname -s)
  case "$kernel" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) os=$kernel ;;
  esac
  if [ "$(uname -o 2>/dev/null || :)" = Android ]; then os=android; fi
  machine=$(uname -m)
  case "$machine" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    i[36]86) arch=386 ;;
    *) arch=$machine ;;
  esac
  case "$os-$arch" in
    # iSH on iOS/iPadOS emulates 32-bit x86 Linux.
    linux-386) target=ios-ish ;;
    linux-amd64|linux-arm64|darwin-amd64|darwin-arm64|android-arm64) target=$os-$arch ;;
    *) fail "Unsupported platform: $os/$arch" ;;
  esac

  bin_dir=${APPLESEUM_INSTALL_DIR:-$HOME/.local/bin}
  # Termux keeps user commands in PREFIX/bin, which is already on PATH.
  if [ -z "${APPLESEUM_INSTALL_DIR:-}" ] && [ -n "${TERMUX_VERSION:-}" ] && [ -n "${PREFIX:-}" ]; then
    bin_dir=$PREFIX/bin
  fi
  dest=$bin_dir/appleseum
  if [ -e "$dest" ] && [ ! -f "$dest" ]; then fail "The executable path is not a file: $dest"; fi
  # Installation only replaces the executable. The server migrates its data on startup.
  if [ -f "$dest" ]; then updating=true; else updating=false; fi

  if command -v curl >/dev/null 2>&1; then
    downloader=curl
  elif command -v wget >/dev/null 2>&1; then
    downloader=wget
    printf 'curl not found; continuing with wget...\n'
  else
    fail 'curl or wget is required'
  fi

  tmp_dir=$(mktemp -d)
  staged=
  trap 'rm -rf -- "$tmp_dir" ${staged:+"$staged"}' 0
  trap 'exit 1' HUP INT TERM

  release=$releases_url/latest/download
  release_archive=
  if [ "$release_type" = dev ]; then
    tag=$(find_dev_tag) || exit 1
    [ -n "$tag" ] || fail "No dev release has an archive for $target"
    release=$releases_url/download/$tag
    release_archive=appleseum-${tag#appleseum-dev-}-$target.tar.gz
  fi
  download "$release/SHA256SUMS" "$tmp_dir/SHA256SUMS" || fail 'Could not download release checksums'
  archive=
  while read -r sum name; do
    case "$name" in
      appleseum-v*-"$target".tar.gz)
        [ -z "$release_archive" ] || [ "$name" = "$release_archive" ] || continue
        archive=$name expected=$sum
        break
        ;;
    esac
  done <"$tmp_dir/SHA256SUMS"
  case "$archive" in
    '') fail "The release has no archive for $target" ;;
    *[!0-9A-Za-z.-]*) fail "Unexpected archive name: $archive" ;;
  esac

  if [ "$release_type" = prod ]; then tag=${archive%-"$target".tar.gz}; fi
  if [ "$updating" = true ]; then action=Updating; else action=Installing; fi
  printf '%s %s (%s)\n' "$action" "$tag" "$target"
  download "$releases_url/download/$tag/$archive" "$tmp_dir/$archive" || fail "Could not download $archive"
  actual=$(sha256 "$tmp_dir/$archive") || fail 'sha256sum or shasum is required'
  [ "${actual%% *}" = "$expected" ] || fail 'Checksum mismatch; the existing installation was not changed'

  mkdir -p "$bin_dir"
  staged=$(mktemp "$bin_dir/.appleseum.XXXXXX")
  tar -xzOf "$tmp_dir/$archive" appleseum >"$staged" && [ -s "$staged" ] ||
    fail "Could not extract appleseum from $archive; the existing installation was not changed"
  chmod 755 "$staged"
  mv -f -- "$staged" "$dest"
  staged=

  if [ "$updating" = true ]; then printf 'Updated: %s\n' "$dest"; else printf 'Installed: %s\n' "$dest"; fi
  case ":$PATH:" in
    *":$bin_dir:"*) run=appleseum ;;
    *)
      run="\"$dest\""
      printf 'Add this directory to PATH in your shell configuration: %s\n' "$bin_dir"
      ;;
  esac
  if [ "$updating" = true ]; then
    printf 'Data was not changed. If you used --data, keep the same path when starting %s.\n' "$run"
  else
    printf 'Run: %s\n' "$run"
  fi
}

main "$@"
