#!/usr/bin/env sh
set -eu

VERSION="${PEBBLE_VERSION:-latest}"
INSTALL_DIR="${PEBBLE_INSTALL_DIR:-$HOME/.local/bin}"
REPO="${PEBBLE_REPO:-zulandar/pebble}"
FROM_SOURCE=0

usage() {
  cat <<EOF
Install pebble (pb) on Linux or macOS.

Usage:
  install.sh [options]

Options:
  --version <tag|latest>  Release tag to install (env: PEBBLE_VERSION, default: latest)
  --dir <path>            Destination directory (env: PEBBLE_INSTALL_DIR, default: \$HOME/.local/bin)
  --repo <owner/repo>     GitHub repository (env: PEBBLE_REPO, default: zulandar/pebble)
  --from-source           Build locally via CGO_ENABLED=0 go build / go install
  --help                  Show this help message
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || { echo "error: --version requires a value" >&2; exit 1; }
      VERSION="$2"
      shift 2
      ;;
    --dir)
      [ "$#" -ge 2 ] || { echo "error: --dir requires a value" >&2; exit 1; }
      INSTALL_DIR="$2"
      shift 2
      ;;
    --repo)
      [ "$#" -ge 2 ] || { echo "error: --repo requires a value" >&2; exit 1; }
      REPO="$2"
      shift 2
      ;;
    --from-source)
      FROM_SOURCE=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown option '$1'. Run with --help for usage." >&2
      exit 1
      ;;
  esac
done

have_cmd() {
  command -v "$1" >/dev/null 2>&1
}

fetch_to_stdout() {
  _url="$1"
  if have_cmd curl; then
    curl -fsSL -H "User-Agent: pebble-installer" "$_url"
  elif have_cmd wget; then
    wget -qO- --header="User-Agent: pebble-installer" "$_url"
  else
    echo "error: neither curl nor wget is installed." >&2
    exit 1
  fi
}

fetch_to_file() {
  _url="$1"
  _out="$2"
  if have_cmd curl; then
    curl -fsSL -H "User-Agent: pebble-installer" -o "$_out" "$_url"
  elif have_cmd wget; then
    wget -qO "$_out" --header="User-Agent: pebble-installer" "$_url"
  else
    echo "error: neither curl nor wget is installed." >&2
    exit 1
  fi
}

compute_sha256() {
  _file="$1"
  if have_cmd sha256sum; then
    sha256sum "$_file" | awk '{print $1}'
  elif have_cmd shasum; then
    shasum -a 256 "$_file" | awk '{print $1}'
  else
    echo "error: neither sha256sum nor shasum is installed for checksum verification." >&2
    exit 1
  fi
}

detect_os() {
  _os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  case "$_os" in
    linux)  printf '%s' "linux" ;;
    darwin) printf '%s' "darwin" ;;
    *)
      echo "error: unsupported OS '$_os' (supported: linux, darwin)." >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  _arch="$(uname -m)"
  case "$_arch" in
    x86_64|amd64)   printf '%s' "amd64" ;;
    arm64|aarch64)  printf '%s' "arm64" ;;
    *)
      echo "error: unsupported architecture '$_arch' (supported: amd64, arm64)." >&2
      exit 1
      ;;
  esac
}

find_local_repo_root() {
  if [ -f "./go.mod" ] && [ -f "./cmd/pb/main.go" ]; then
    pwd
    return 0
  fi
  _script_dir="$(CDPATH= cd -- "$(dirname -- "$0")" 2>/dev/null && pwd || true)"
  if [ -n "$_script_dir" ]; then
    _parent="$(dirname -- "$_script_dir")"
    if [ -f "$_parent/go.mod" ] && [ -f "$_parent/cmd/pb/main.go" ]; then
      printf '%s' "$_parent"
      return 0
    fi
  fi
  return 1
}

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

mkdir -p "$INSTALL_DIR"
DEST_BIN="$INSTALL_DIR/pb"

if [ "$FROM_SOURCE" -eq 1 ]; then
  if ! have_cmd go; then
    echo "error: Go toolchain ('go') is required for --from-source installation." >&2
    exit 1
  fi

  if LOCAL_ROOT="$(find_local_repo_root)"; then
    echo "Building pb from local checkout at $LOCAL_ROOT..."
    VER="dev"
    COMMIT="none"
    DATE_UTC="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    if have_cmd git; then
      _tag="$(git -C "$LOCAL_ROOT" describe --tags --exact-match 2>/dev/null || true)"
      if [ -n "$_tag" ]; then
        VER="$_tag"
      fi
      _sha="$(git -C "$LOCAL_ROOT" rev-parse --short HEAD 2>/dev/null || true)"
      if [ -n "$_sha" ]; then
        COMMIT="$_sha"
      fi
    fi

    MODULE="github.com/$REPO"
    _mod_line="$(head -n 1 "$LOCAL_ROOT/go.mod" || true)"
    case "$_mod_line" in
      "module "*)
        MODULE="$(printf '%s' "$_mod_line" | awk '{print $2}')"
        ;;
    esac

    LDFLAGS="-s -w -X ${MODULE}/internal/version.Version=${VER} -X ${MODULE}/internal/version.Commit=${COMMIT} -X ${MODULE}/internal/version.Date=${DATE_UTC}"
    TMP_BIN="$INSTALL_DIR/pb.tmp.$$"
    (
      cd "$LOCAL_ROOT"
      CGO_ENABLED=0 go build -ldflags "$LDFLAGS" -o "$TMP_BIN" ./cmd/pb
    )
    chmod 755 "$TMP_BIN"
    mv -f "$TMP_BIN" "$DEST_BIN"
  else
    INSTALL_REF="$VERSION"
    PKG="github.com/${REPO}/cmd/pb@${INSTALL_REF}"
    echo "Installing pb via 'go install $PKG'..."
    GOBIN="$INSTALL_DIR" CGO_ENABLED=0 go install "$PKG"
    chmod 755 "$DEST_BIN"
  fi
else
  OS="$(detect_os)"
  ARCH="$(detect_arch)"

  RESOLVED_TAG="$VERSION"
  if [ "$RESOLVED_TAG" = "latest" ]; then
    API_URL="https://api.github.com/repos/${REPO}/releases/latest"
    echo "Resolving latest release for ${REPO}..."
    if ! RELEASE_JSON="$(fetch_to_stdout "$API_URL" 2>/dev/null)"; then
      echo "error: could not fetch latest GitHub release for '${REPO}'." >&2
      echo "hint: if no release is published yet, re-run with --from-source to build locally with Go." >&2
      exit 1
    fi
    RESOLVED_TAG="$(printf '%s' "$RELEASE_JSON" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
    if [ -z "$RESOLVED_TAG" ]; then
      echo "error: no GitHub release tag found for '${REPO}'." >&2
      echo "hint: re-run with --from-source to build locally with Go." >&2
      exit 1
    fi
  fi

  VER_NO_V="${RESOLVED_TAG#v}"
  ARCHIVE_NAME="pebble_${VER_NO_V}_${OS}_${ARCH}.tar.gz"
  BASE_URL="https://github.com/${REPO}/releases/download/${RESOLVED_TAG}"
  ARCHIVE_PATH="$TMP_DIR/$ARCHIVE_NAME"
  CHECKSUMS_PATH="$TMP_DIR/checksums.txt"

  echo "Downloading ${ARCHIVE_NAME} (${RESOLVED_TAG})..."
  if ! fetch_to_file "${BASE_URL}/${ARCHIVE_NAME}" "$ARCHIVE_PATH"; then
    echo "error: failed to download ${BASE_URL}/${ARCHIVE_NAME}." >&2
    echo "hint: verify the version tag or re-run with --from-source." >&2
    exit 1
  fi
  if ! fetch_to_file "${BASE_URL}/checksums.txt" "$CHECKSUMS_PATH"; then
    echo "error: failed to download ${BASE_URL}/checksums.txt." >&2
    exit 1
  fi

  EXPECTED_HASH="$(awk -v name="$ARCHIVE_NAME" '{ f=$2; sub(/^\*/, "", f); if (f == name) { print tolower($1); exit } }' "$CHECKSUMS_PATH")"
  if [ -z "$EXPECTED_HASH" ]; then
    echo "error: checksum entry for '${ARCHIVE_NAME}' not found in checksums.txt." >&2
    exit 1
  fi

  ACTUAL_HASH="$(compute_sha256 "$ARCHIVE_PATH" | tr '[:upper:]' '[:lower:]')"
  if [ "$ACTUAL_HASH" != "$EXPECTED_HASH" ]; then
    echo "error: SHA256 mismatch for ${ARCHIVE_NAME}: expected ${EXPECTED_HASH}, got ${ACTUAL_HASH}" >&2
    exit 1
  fi
  echo "Verified SHA256 checksum (${ACTUAL_HASH})."

  tar -xzf "$ARCHIVE_PATH" -C "$TMP_DIR"
  if [ ! -f "$TMP_DIR/pb" ]; then
    echo "error: expected 'pb' binary inside ${ARCHIVE_NAME}." >&2
    exit 1
  fi

  TMP_BIN="$INSTALL_DIR/pb.tmp.$$"
  cp "$TMP_DIR/pb" "$TMP_BIN"
  chmod 755 "$TMP_BIN"
  mv -f "$TMP_BIN" "$DEST_BIN"
fi

echo ""
echo "Installed pb to $DEST_BIN"
"$DEST_BIN" version

case ":${PATH:-}:" in
  *":${INSTALL_DIR}:"*)
    ;;
  *)
    echo ""
    echo "Note: '${INSTALL_DIR}' is not currently in your PATH. Add it with:"
    echo "  zsh:  echo 'export PATH=\"${INSTALL_DIR}:\$PATH\"' >> ~/.zshrc && source ~/.zshrc"
    echo "  bash: echo 'export PATH=\"${INSTALL_DIR}:\$PATH\"' >> ~/.bashrc && source ~/.bashrc"
    echo "  fish: fish_add_path \"${INSTALL_DIR}\""
    ;;
esac

echo ""
echo "Next steps:"
echo "  pb init             # Initialize Pebble in a Git repository"
echo "  pb skill install    # Install the embedded agent SKILL.md"
