#!/usr/bin/env sh
set -eu

REPO="${ANDON_REPO:-AwayerCode/Andon}"
VERSION_INPUT="${ANDON_VERSION:-}"
DOWNLOAD_BASE="${ANDON_DOWNLOAD_BASE:-}"
BINDIR="${ANDON_BINDIR:-${BINDIR:-${HOME:-}/.local/bin}}"

TMP_DIR=""
STAGED_BIN=""

cleanup() {
  if [ -n "$STAGED_BIN" ] && [ -e "$STAGED_BIN" ]; then
    rm -f "$STAGED_BIN"
  fi
  if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR"
  fi
}
trap cleanup EXIT INT TERM HUP

fail() {
  printf 'andon installer error: %s\n' "$1" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || fail "required command not found: $1"
}

detect_os() {
  raw_os="$(uname -s 2>/dev/null || true)"
  case "$raw_os" in
    Darwin) printf '%s' "darwin" ;;
    Linux)  printf '%s' "linux" ;;
    *)      fail "unsupported operating system: ${raw_os:-unknown} (supported: Darwin, Linux)" ;;
  esac
}

detect_arch() {
  raw_arch="$(uname -m 2>/dev/null || true)"
  case "$raw_arch" in
    x86_64|amd64)   printf '%s' "amd64" ;;
    arm64|aarch64)  printf '%s' "arm64" ;;
    *)              fail "unsupported CPU architecture: ${raw_arch:-unknown} (supported: amd64, arm64)" ;;
  esac
}

download_file() {
  url="$1"
  dest="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL -H "User-Agent: andon-installer" -o "$dest" "$url" \
      || fail "failed to download ${url}"
  elif command -v wget >/dev/null 2>&1; then
    wget -q --header="User-Agent: andon-installer" -O "$dest" "$url" \
      || fail "failed to download ${url}"
  else
    fail "neither curl nor wget is installed"
  fi
}

fetch_latest_version() {
  latest_url="https://github.com/${REPO}/releases/latest"
  api_url="https://api.github.com/repos/${REPO}/releases/latest"
  tag=""

  # Primary: resolve redirect Location (zero GitHub API rate-limit quota).
  if command -v curl >/dev/null 2>&1; then
    loc="$(curl -fsSI -H "User-Agent: andon-installer" "$latest_url" 2>/dev/null \
      | tr -d '\r' \
      | awk 'tolower($1) == "location:" { print $2; exit }')" || true
    case "$loc" in
      */releases/tag/*)
        tag="${loc##*/releases/tag/}"
        tag="${tag%%\?*}"
        tag="${tag%%#*}"
        tag="${tag%%/}"
        ;;
    esac
  fi

  if [ -n "$tag" ]; then
    printf '%s' "$tag"
    return 0
  fi

  # Fallback: GitHub REST API (uses GH_TOKEN / GITHUB_TOKEN when set).
  gh_tok="${GH_TOKEN:-${GITHUB_TOKEN:-}}"
  api_json=""
  if command -v curl >/dev/null 2>&1; then
    if [ -n "$gh_tok" ]; then
      api_json="$(curl -fsSL -H "Accept: application/vnd.github+json" -H "User-Agent: andon-installer" -H "Authorization: Bearer ${gh_tok}" "$api_url")" \
        || fail "failed to query latest release from ${api_url}"
    else
      api_json="$(curl -fsSL -H "Accept: application/vnd.github+json" -H "User-Agent: andon-installer" "$api_url")" \
        || fail "failed to query latest release from ${api_url}"
    fi
  elif command -v wget >/dev/null 2>&1; then
    if [ -n "$gh_tok" ]; then
      api_json="$(wget -qO- --header="Accept: application/vnd.github+json" --header="User-Agent: andon-installer" --header="Authorization: Bearer ${gh_tok}" "$api_url")" \
        || fail "failed to query latest release from ${api_url}"
    else
      api_json="$(wget -qO- --header="Accept: application/vnd.github+json" --header="User-Agent: andon-installer" "$api_url")" \
        || fail "failed to query latest release from ${api_url}"
    fi
  else
    fail "neither curl nor wget is installed"
  fi

  tag="$(printf '%s\n' "$api_json" | tr ',' '\n' | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  [ -n "$tag" ] || fail "could not determine latest release tag from ${api_url}"
  printf '%s' "$tag"
}

normalize_version() {
  ver="$1"
  case "$ver" in
    ""|*" "*|*"	"*|*"/"*|*"\\"*|*".."*)
      fail "invalid ANDON_VERSION: ${ver}"
      ;;
    v*)
      printf '%s' "$ver"
      ;;
    *)
      printf 'v%s' "$ver"
      ;;
  esac
}

compute_sha256() {
  file_path="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file_path" | awk '{print $1}' | tr 'A-F' 'a-f'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file_path" | awk '{print $1}' | tr 'A-F' 'a-f'
  else
    fail "sha256sum or shasum is required to verify download checksum"
  fi
}

extract_expected_sha256() {
  sums_file="$1"
  target_name="$2"
  awk -v target="$target_name" '
    {
      sub(/\r$/, "", $0)
      if (NF >= 2) {
        hash = $1
        file = $2
        sub(/^\*/, "", file)
        if (file == target) {
          print hash
          exit
        }
      }
    }
  ' "$sums_file" | tr 'A-F' 'a-f'
}

validate_sha256_hex() {
  hex="$1"
  case "$hex" in
    *[!0-9a-f]*) return 1 ;;
  esac
  [ "${#hex}" -eq 64 ]
}

main() {
  [ -n "$BINDIR" ] && [ "$BINDIR" != "/.local/bin" ] || fail "BINDIR is empty; set ANDON_BINDIR, BINDIR, or HOME"
  need_cmd tar
  need_cmd awk
  need_cmd mktemp

  OS="$(detect_os)"
  ARCH="$(detect_arch)"

  if [ -n "$VERSION_INPUT" ]; then
    VERSION="$(normalize_version "$VERSION_INPUT")"
  else
    VERSION="$(fetch_latest_version)"
    VERSION="$(normalize_version "$VERSION")"
  fi

  if [ -n "$DOWNLOAD_BASE" ]; then
    BASE_URL="${DOWNLOAD_BASE%/}"
  else
    BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
  fi

  ARCHIVE_NAME="andon_${VERSION}_${OS}_${ARCH}.tar.gz"
  ARCHIVE_URL="${BASE_URL}/${ARCHIVE_NAME}"
  SUMS_URL="${BASE_URL}/SHA256SUMS"

  TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/andon-install.XXXXXX")"
  ARCHIVE_PATH="${TMP_DIR}/${ARCHIVE_NAME}"
  SUMS_PATH="${TMP_DIR}/SHA256SUMS"
  EXTRACT_DIR="${TMP_DIR}/extract"

  printf 'Installing andon %s (%s/%s)...\n' "$VERSION" "$OS" "$ARCH"
  download_file "$ARCHIVE_URL" "$ARCHIVE_PATH"
  download_file "$SUMS_URL" "$SUMS_PATH"

  EXPECTED_SHA="$(extract_expected_sha256 "$SUMS_PATH" "$ARCHIVE_NAME")"
  [ -n "$EXPECTED_SHA" ] || fail "checksum entry for ${ARCHIVE_NAME} not found in SHA256SUMS"
  validate_sha256_hex "$EXPECTED_SHA" || fail "invalid SHA256 value in SHA256SUMS for ${ARCHIVE_NAME}"

  ACTUAL_SHA="$(compute_sha256 "$ARCHIVE_PATH")"
  validate_sha256_hex "$ACTUAL_SHA" || fail "failed to compute SHA256 for ${ARCHIVE_NAME}"

  if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    fail "SHA256 checksum mismatch for ${ARCHIVE_NAME} (expected: ${EXPECTED_SHA}, actual: ${ACTUAL_SHA}); aborting without modifying ${BINDIR}/andon"
  fi
  printf 'SHA256 checksum verified: %s\n' "$ACTUAL_SHA"

  mkdir -p "$EXTRACT_DIR"
  tar -xzf "$ARCHIVE_PATH" -C "$EXTRACT_DIR" || fail "failed to extract ${ARCHIVE_NAME}"
  [ -f "${EXTRACT_DIR}/andon" ] || fail "archive ${ARCHIVE_NAME} does not contain expected andon binary"

  mkdir -p "$BINDIR"
  STAGED_BIN="$(mktemp "${BINDIR}/.andon.tmp.XXXXXX")"
  cp "${EXTRACT_DIR}/andon" "$STAGED_BIN"
  chmod 0755 "$STAGED_BIN"
  mv -f "$STAGED_BIN" "${BINDIR}/andon"
  STAGED_BIN=""

  printf 'Installed andon to %s/andon\n' "$BINDIR"
  "${BINDIR}/andon" version

  case ":${PATH:-}:" in
    *":${BINDIR}:"*) ;;
    *)
      printf '\nNote: %s is not in your PATH. Add it to your shell profile:\n' "$BINDIR"
      printf '  export PATH="%s:$PATH"\n' "$BINDIR"
      ;;
  esac

  printf '\nNext steps in a target Git repository:\n'
  printf '  andon init\n'
  printf '  andon doctor\n'
  printf 'If upgrading an existing repository, refresh project-level skills with:\n'
  printf '  andon skill install --force\n'
}

main "$@"
