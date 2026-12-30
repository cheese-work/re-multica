#!/usr/bin/env bash
# Multica installer — installs the CLI and optionally provisions a self-host server.
#
# Install / upgrade CLI only:
#   curl -fsSL https://raw.githubusercontent.com/cheese-work/re-multica/main/scripts/install.sh | bash
#
# Install CLI + provision self-host server:
#   curl -fsSL https://raw.githubusercontent.com/cheese-work/re-multica/main/scripts/install.sh | bash -s -- --with-server
#
# After installation, run `multica setup` to configure your environment.
#
set -euo pipefail

# ---------------------------------------------------------------------------
# Configuration
# ---------------------------------------------------------------------------
REPO_URL="https://github.com/multica-ai/multica.git"
REPO_WEB_URL="https://github.com/multica-ai/multica"  # without .git, for GitHub web APIs
INSTALL_DIR="${MULTICA_INSTALL_DIR:-$HOME/.multica/server}"
CLI_REPO_URL="https://github.com/cheese-work/re-multica"

# Host ports Compose reported after `up -d`; set by setup_server and reused by
# the summary so the health check and the printed URLs cannot diverge.
SELFHOST_BACKEND_PORT=""
SELFHOST_FRONTEND_PORT=""

# Result of setup_server's health check; the summary reports backend readiness
# from it instead of assuming the stack answered.
SELFHOST_BACKEND_READY=false

# Colors (disabled when not a terminal)
if [ -t 1 ] || [ -t 2 ]; then
  BOLD='\033[1m'
  GREEN='\033[0;32m'
  YELLOW='\033[0;33m'
  RED='\033[0;31m'
  CYAN='\033[0;36m'
  RESET='\033[0m'
else
  BOLD='' GREEN='' YELLOW='' RED='' CYAN='' RESET=''
fi

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------
info()  { printf "${BOLD}${CYAN}==> %s${RESET}\n" "$*"; }
ok()    { printf "${BOLD}${GREEN}✓ %s${RESET}\n" "$*"; }
warn()  { printf "${BOLD}${YELLOW}⚠ %s${RESET}\n" "$*" >&2; }
fail()  { printf "${BOLD}${RED}✗ %s${RESET}\n" "$*" >&2; exit 1; }

command_exists() { command -v "$1" >/dev/null 2>&1; }

running_in_ssh_session() {
  [ -n "${SSH_CONNECTION:-}" ] || [ -n "${SSH_CLIENT:-}" ] || [ -n "${SSH_TTY:-}" ]
}

print_remote_server_token_hint() {
  if ! running_in_ssh_session; then
    return
  fi

  printf "  ${BOLD}Looks like a remote/SSH session.${RESET} Browser login may not be able to call back to this machine's localhost.\n"
  printf "  Token login is usually simpler here:\n"
  printf "     1. On your local computer, open ${CYAN}https://multica.ai/settings?tab=tokens${RESET}\n"
  printf "        and create a token under ${BOLD}Settings > API Tokens${RESET}.\n"
  printf "     2. On this server, run:\n"
  printf "        ${CYAN}multica login --token <YOUR_TOKEN>${RESET}\n"
  printf "        ${CYAN}multica daemon start${RESET}\n"
  printf "\n"
}

# Host port Docker Compose actually published for a service.
#
# This is the only authority. Compose's interpolation gives the calling process
# environment precedence over .env, so an ambient PORT / BACKEND_PORT / API_PORT
# / SERVER_PORT / FRONTEND_PORT moves the published port without touching the
# file. Re-deriving the port from .env alone made the installer probe and print
# a port the stack was never published on (#6145). Must be called from the
# installation directory, after `up -d`.
compose_published_port() {
  local service=$1 container_port=$2 published

  published="$(docker compose -f docker-compose.selfhost.yml port "$service" "$container_port" 2>/dev/null | tail -n 1)"
  published="${published##*:}"
  published="${published%$'\r'}"

  case "$published" in
    "" | *[!0-9]*) return 1 ;;
  esac

  printf "%s" "$published"
}

# Host port the compose file is configured to publish for a container port,
# resolved by Compose itself (`docker compose config`) so it follows the same
# environment-over-.env precedence as `up`. Only used by the occupied-port
# preflight below; returns non-zero when Compose cannot resolve it, in which
# case the preflight is skipped and `up` behaves as before. Must be called from
# the installation directory.
compose_configured_port() {
  local container_port=$1 configured

  configured="$(docker compose -f docker-compose.selfhost.yml config --format json 2>/dev/null |
    awk -v target="$container_port" '
      /"target":/ { t = $0; gsub(/[^0-9]/, "", t); next }
      /"published":/ {
        p = $0; gsub(/[^0-9]/, "", p)
        if (t == target && p != "") { print p; exit }
      }
    ' || true)"

  case "$configured" in
    "" | *[!0-9]*) return 1 ;;
  esac

  printf "%s" "$configured"
}

# True when something already accepts connections on 127.0.0.1:<port>, the
# address the self-host stack publishes on. Uses bash's /dev/tcp so no extra
# tool (lsof / ss / netstat) is needed; where that is unavailable the port is
# simply treated as free.
host_port_in_use() {
  (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
}

# Fail early, with a fix the user can act on, when this machine's Docker Compose
# cannot run the self-host stack. Without this, a missing Compose v2 plugin or a
# Compose release too old for the file's top-level `name:` only surfaces once
# `pull` / `up` runs, as a bare "(root) Additional property name is not allowed"
# (#1401). `config --quiet` validates the file and .env the same way `up` would,
# without contacting the Docker daemon. Must be called from the installation
# directory.
check_compose_supports_selfhost() {
  local version output

  if ! version="$(docker compose version 2>/dev/null)"; then
    fail "Docker Compose v2 is required, but 'docker compose' is not available.
  The legacy standalone 'docker-compose' (v1) is not supported.
  Install or update Docker Desktop, or on Linux the docker-compose-plugin package:
    https://docs.docker.com/compose/install/
  Then re-run the installer."
  fi

  if output="$(docker compose -f docker-compose.selfhost.yml config --quiet 2>&1)"; then
    return
  fi

  case "$output" in
    *"Additional property"*)
      fail "Your Docker Compose is too old for Multica's docker-compose.selfhost.yml.
  Found: ${version}
  Compose said: ${output}
  Update Docker Desktop, or on Linux the docker-compose-plugin package, to the latest release:
    https://docs.docker.com/compose/install/
  Then re-run the installer."
      ;;
    *)
      fail "Docker Compose could not load $INSTALL_DIR/docker-compose.selfhost.yml:
  ${output}
  Fix the problem above (for example a malformed line in $INSTALL_DIR/.env) and re-run the installer."
      ;;
  esac
}

# Fail before pulling and starting anything when a host port the stack needs is
# already taken, instead of letting Docker abort halfway through `up -d` with
# "port is already allocated" (#883). A port this installation's own running
# stack already publishes is not a conflict: re-running the installer to
# upgrade recreates those containers in place.
check_selfhost_ports() {
  local service container_port setting port
  for service in backend frontend; do
    case "$service" in
      backend)
        container_port=8080
        setting="PORT=<free port> in $INSTALL_DIR/.env (or BACKEND_PORT / API_PORT / SERVER_PORT if you already set one of those)"
        ;;
      frontend)
        container_port=3000
        setting="FRONTEND_PORT=<free port> in $INSTALL_DIR/.env"
        ;;
    esac

    port="$(compose_configured_port "$container_port")" || continue
    if [ "$(compose_published_port "$service" "$container_port" || true)" = "$port" ]; then
      continue
    fi

    if host_port_in_use "$port"; then
      fail "Port $port is already in use on this machine, so the Multica $service cannot be published on it.
  Stop whatever is listening there (see: lsof -nP -iTCP:$port -sTCP:LISTEN),
  or pick another port: set $setting
  and re-run the installer."
    fi
  done
}

detect_os() {
  case "$(uname -s)" in
    Darwin) OS="darwin" ;;
    Linux)  OS="linux" ;;
    MINGW*|MSYS*|CYGWIN*)
            fail "This script does not support Windows. Use the PowerShell installer instead:
  irm https://raw.githubusercontent.com/multica-ai/multica/main/scripts/install.ps1 | iex" ;;
    *)      fail "Unsupported operating system: $(uname -s). Multica supports macOS, Linux, and Windows." ;;
  esac

  ARCH="$(uname -m)"
  case "$ARCH" in
    x86_64)  ARCH="amd64" ;;
    aarch64) ARCH="arm64" ;;
    arm64)   ARCH="arm64" ;;
    *)       fail "Unsupported architecture: $ARCH" ;;
  esac
}

# ---------------------------------------------------------------------------
# CLI Installation
# ---------------------------------------------------------------------------
latest_cli_tag() {
  local tag entries
  local pattern='^v[0-9]+\.[0-9]+\.[0-9]+-[0-9]{8}-[0-9]{4}$'
  tag="$(curl -fsSI "$CLI_REPO_URL/releases/latest" |
    awk -v prefix="$CLI_REPO_URL/releases/tag/" '
      tolower($1) == "location:" && index($2, prefix) == 1 {
        sub(/\r$/, "", $2); print substr($2, length(prefix) + 1)
      }')" || tag=""
  if [[ "$tag" =~ $pattern ]]; then
    printf '%s' "$tag"
    return
  fi

  # The public release feed is also available on systems without a JSON parser.
  entries="$(curl -fsSL "$CLI_REPO_URL/releases.atom" |
    sed -n 's|^[[:space:]]*<id>tag:github.com,2008:Repository/[0-9][0-9]*/\([^<]*\)</id>[[:space:]]*$|\1|p')" || return 1
  while IFS= read -r tag; do
    if [[ "$tag" =~ $pattern ]]; then
      printf '%s' "$tag"
      return
    fi
  done <<<"$entries"
  return 1
}

install_cli_binary() (
  local tag="$1" bin_dir="$2" tmp_dir
  local asset="multica-cli-${tag#v}-$OS-$ARCH.tar.gz"
  local download="$CLI_REPO_URL/releases/download/$tag"
  refuse_managed "$bin_dir/multica"

  tmp_dir="$(mktemp -d)"
  trap 'rm -rf "$tmp_dir"' EXIT

  curl -fsSL "$download/checksums.txt" -o "$tmp_dir/checksums.txt" ||
    fail "Could not download the Re-Multica CLI checksum manifest."
  awk -v asset="$asset" '$2 == asset { print $1 "  " asset }' "$tmp_dir/checksums.txt" >"$tmp_dir/checksum"
  [ -s "$tmp_dir/checksum" ] || fail "Release $tag has no checksum for $OS/$ARCH."
  info "Downloading $asset from Re-Multica..."
  curl -fsSL "$download/$asset" -o "$tmp_dir/$asset" || fail "Failed to download CLI binary."
  local -a check=(shasum -a 256)
  if command_exists sha256sum; then check=(sha256sum); fi
  (cd "$tmp_dir" && "${check[@]}" -c checksum) || fail "Checksum verification failed for $asset."
  tar -xzf "$tmp_dir/$asset" -C "$tmp_dir" multica
  chmod +x "$tmp_dir/multica"

  if [ "$bin_dir" = "$HOME/.local/bin" ]; then
    mkdir -p "$bin_dir"
  fi
  if [ -w "$bin_dir" ]; then
    mv "$tmp_dir/multica" "$bin_dir/multica"
  else
    sudo mv "$tmp_dir/multica" "$bin_dir/multica" ||
      fail "Could not install to $bin_dir. Choose a writable directory via MULTICA_BIN_DIR."
  fi
  ok "Re-Multica CLI installed to $bin_dir/multica"
)

# An update helper owns a marked binary and replaces it only under its own lock.
# The marker sits beside the binary itself, so follow links to it. No
# `readlink -f`: older macOS lacks it.
refuse_managed() {
  local path="$1" link hops=0
  while :; do
    [ ! -e "$path.update-journal" ] || fail "$path is managed by an update helper; run 'multica update' instead."
    [ -L "$path" ] && [ "$hops" -lt 40 ] || return 0
    link="$(readlink "$path")"
    case "$link" in
      /*) path="$link" ;;
      *) path="$(dirname "$path")/$link" ;;
    esac
    hops=$((hops + 1))
  done
}

add_to_path() {
  local dir="$1" rc line prepend
  case "${SHELL:-}" in
    */zsh) rc="$HOME/.zshrc" ;;
    */bash)
      rc="$HOME/.bashrc"
      [ "$OS" != darwin ] || rc="$HOME/.bash_profile"
      ;;
    *) rc="" ;;
  esac
  prepend="$(printf 'export PATH=%q:$PATH' "$dir")"
  line="$prepend"
  if [ "${2:-}" = append ]; then
    line="$(printf 'export PATH=$PATH:%q' "$dir")"
  fi
  if [ -n "$rc" ] && ! grep -Fqx -e "$line" -e "$prepend" "$rc" 2>/dev/null; then
    { printf '\n# Added by Multica installer\n%s\n' "$line" >>"$rc"; } 2>/dev/null || true
  fi
  warn "To use the installed CLI in this terminal, run: $line"
}

get_latest_version() {
  # grep exits 1 when no match; use `|| true` to avoid triggering pipefail
  curl -sI "$REPO_WEB_URL/releases/latest" 2>/dev/null | grep -i '^location:' | sed 's/.*tag\///' | tr -d '\r\n' || true
}

get_selfhost_ref() {
  if [ -n "${MULTICA_SELFHOST_REF:-}" ]; then
    printf '%s' "$MULTICA_SELFHOST_REF"
    return
  fi

  local latest
  latest=$(get_latest_version)
  if [ -n "$latest" ]; then
    printf '%s' "$latest"
    return
  fi

  printf '%s' "main"
}

checkout_server_ref() {
  local ref="$1"
  local expected="" head=""

  # Fetch and checkout are best-effort: a missing remote or a shallow clone
  # should not abort here. The comparison below is what decides success.
  if [ "$ref" = "main" ]; then
    git fetch origin main --depth 1 2>/dev/null || true
    git checkout --force main 2>/dev/null || true
    git reset --hard origin/main 2>/dev/null || true
    expected=$(git rev-parse --verify --quiet 'origin/main^{commit}' 2>/dev/null || true)
  else
    git fetch origin --tags --force 2>/dev/null || true
    if git rev-parse --verify --quiet "refs/tags/$ref" >/dev/null; then
      git checkout --force "$ref" 2>/dev/null || git checkout --force "tags/$ref" 2>/dev/null || true
    else
      git fetch origin "$ref" --depth 1 2>/dev/null || true
      git checkout --force "$ref" 2>/dev/null || true
    fi
    expected=$(git rev-parse --verify --quiet "${ref}^{commit}" 2>/dev/null || true)
  fi

  head=$(git rev-parse --verify --quiet HEAD 2>/dev/null || true)
  if [ -z "$expected" ] || [ "$expected" != "$head" ]; then
    return 1
  fi
}

pull_official_selfhost_images() {
  if docker compose -f docker-compose.selfhost.yml pull; then
    return
  fi

  echo ""
  warn "Official images for the selected self-host channel are not published yet."
  echo "This can happen before the first GHCR release is available."
  echo "From $INSTALL_DIR, build from source instead:"
  echo "  docker compose -f docker-compose.selfhost.yml -f docker-compose.selfhost.build.yml up -d --build"
  exit 1
}

install_cli() {
  local print_bin_dir="${1:-}"
  local bin_dir="${MULTICA_BIN_DIR:-/usr/local/bin}" latest current=""
  if [ -z "${MULTICA_BIN_DIR:-}" ] && [ ! -x "$bin_dir/multica" ] &&
    { [ "$OS" = darwin ] || [ ! -w "$bin_dir" ]; }; then
    bin_dir="$HOME/.local/bin"
  fi

  if ! latest="$(latest_cli_tag)"; then
    if [ -z "$print_bin_dir" ] && command_exists multica; then
      warn "Could not determine the latest Multica CLI release; keeping the installed CLI. Re-run the installer when the fork release is available."
      return
    fi
    fail "Could not determine the latest Multica CLI release for Re-Multica."
  fi

  if [ -x "$bin_dir/multica" ]; then
    current="$("$bin_dir/multica" version 2>/dev/null | awk 'NR==1 {print $2}' || true)"
  fi
  if [ "${current#v}" = "${latest#v}" ]; then
    ok "Multica CLI is up to date ($current)"
  else
    install_cli_binary "$latest" "$bin_dir"
  fi

  if [ "$(command -v multica || true)" != "$bin_dir/multica" ]; then
    add_to_path "$bin_dir"
  fi
  if [ "$print_bin_dir" = "--print-bin-dir" ]; then
    printf '%s\n' "$bin_dir" >&3
  fi
}

# Keep this list aligned with scripts/agent-cli-command-names.txt. This script
# also runs straight from curl, without access to the rest of the checkout.
offer_agent_cli() (
  local agent choice url shell login
  for agent in agy amp claude codebuddy codearts codex copilot cursor-agent deveco \
    devin dim droid dsh grok hermes kimi kiro-cli mcode muse omp openclaw \
    opencode pi qodercli qoderclicn qwen qwenpaw reasonix traecli zeroclaw zcode; do
    if command_exists "$agent"; then
      return 0
    fi
  done

  if [ -z "${CI:-}" ] && { [ -t 1 ] || [ -t 2 ]; } &&
    { exec 4<>/dev/tty; } 2>/dev/null; then
    printf '\nInstall an agent CLI?\n  1) Claude Code\n  2) Codex\n  Enter to skip [default]: ' >&4
    IFS= read -r choice <&4 || choice=''
  else
    choice=''
  fi

  case "$choice" in
    1) agent=claude url=https://claude.ai/install.sh shell=bash login=claude ;;
    2) agent=codex url=https://chatgpt.com/codex/install.sh shell=sh login='codex login' ;;
    *) agent='' ;;
  esac

  if [ -n "$agent" ]; then
    # Release output (fd 3 in --print-bin-dir mode) is private to Multica.
    # Both official installers put their CLI in the user's .local/bin.
    if (curl -fsSL "$url" | CODEX_INSTALL_DIR="$HOME/.local/bin" "$shell") 3>&- >&4 2>&4 &&
      [ -x "$HOME/.local/bin/$agent" ]; then
      if [ "$agent" = claude ]; then
        # Keep the Multica binary selected by the installer ahead of this directory.
        add_to_path "$HOME/.local/bin" append
      elif [ -z "${1:-}" ] && ! command_exists "$agent"; then
        warn 'If needed in this terminal, run: export PATH="$HOME/.local/bin:$PATH"'
      fi
      info "Run '$login' to sign in. After Multica setup, run 'multica daemon start'."
      return 0
    fi
    warn "Could not install $agent. The Multica CLI is ready."
  fi

  printf '\nInstall and sign in to an agent CLI before starting the Multica daemon:\n' >&2
  printf '  Claude Code: https://code.claude.com/docs/en/setup\n' >&2
  printf '  Codex: https://github.com/openai/codex#quickstart\n' >&2
  printf "  After Multica setup, run 'multica daemon start'.\n" >&2
)

# ---------------------------------------------------------------------------
# Docker check
# ---------------------------------------------------------------------------
check_docker() {
  if ! command_exists docker; then
    printf "\n"
    fail "Docker is not installed. Multica self-hosting requires Docker and Docker Compose.

Install Docker:
  macOS:  https://docs.docker.com/desktop/install/mac-install/
  Linux:  https://docs.docker.com/engine/install/

After installing Docker, re-run this script with --with-server."
  fi

  if ! docker info >/dev/null 2>&1; then
    fail "Docker is installed but not running. Please start Docker and re-run this script."
  fi

  ok "Docker is available"
}

# ---------------------------------------------------------------------------
# Server setup (self-host / --with-server)
# ---------------------------------------------------------------------------
setup_server() {
  info "Setting up Multica server..."
  local server_ref
  server_ref=$(get_selfhost_ref)
  info "Using self-host assets from ${server_ref}..."

  if [ -d "$INSTALL_DIR/.git" ]; then
    info "Updating existing installation at $INSTALL_DIR..."
    cd "$INSTALL_DIR"
  else
    info "Cloning Multica repository..."
    if ! command_exists git; then
      fail "Git is not installed. Please install git and re-run."
    fi
    # Remove leftover directory from a previously interrupted clone
    if [ -d "$INSTALL_DIR" ]; then
      warn "Removing incomplete installation at $INSTALL_DIR..."
      rm -rf "$INSTALL_DIR"
    fi
    mkdir -p "$(dirname "$INSTALL_DIR")"
    git clone --depth 1 "$REPO_URL" "$INSTALL_DIR"
    cd "$INSTALL_DIR"
  fi

  if ! checkout_server_ref "$server_ref"; then
    fail "Could not check out $server_ref at $INSTALL_DIR. Check your network connection and re-run the installer."
  fi

  ok "Repository ready at $INSTALL_DIR ($server_ref)"

  # Generate .env if needed
  if [ ! -f .env ]; then
    info "Creating .env with random secrets..."
    cp .env.example .env
    local jwt pgpass
    jwt=$(openssl rand -hex 32)
    pgpass=$(openssl rand -hex 24)
    if [ "$(uname -s)" = "Darwin" ]; then
      sed -i '' "s/^JWT_SECRET=.*/JWT_SECRET=$jwt/" .env
      sed -i '' "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$pgpass/" .env
      sed -i '' -E "s#^(DATABASE_URL=postgres://[^:]+:)[^@]*(@.*)#\1$pgpass\2#" .env
    else
      sed -i "s/^JWT_SECRET=.*/JWT_SECRET=$jwt/" .env
      sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$pgpass/" .env
      sed -i -E "s#^(DATABASE_URL=postgres://[^:]+:)[^@]*(@.*)#\1$pgpass\2#" .env
    fi
    ok "Generated .env with random JWT_SECRET and POSTGRES_PASSWORD"
  else
    ok "Using existing .env"
  fi

  check_compose_supports_selfhost
  check_selfhost_ports

  # Start Docker Compose
  info "Pulling official Multica images..."
  pull_official_selfhost_images
  info "Starting Multica services (this may take a few minutes on first run)..."
  docker compose -f docker-compose.selfhost.yml up -d

  # Read the ports Compose actually published, once, and reuse them for both the
  # health check and the summary so the two can never disagree.
  if ! SELFHOST_BACKEND_PORT="$(compose_published_port backend 8080)"; then
    fail "Started the stack but could not read the backend host port from Docker Compose.
  Check it with: cd $INSTALL_DIR && docker compose -f docker-compose.selfhost.yml ps"
  fi
  if ! SELFHOST_FRONTEND_PORT="$(compose_published_port frontend 3000)"; then
    fail "Started the stack but could not read the frontend host port from Docker Compose.
  Check it with: cd $INSTALL_DIR && docker compose -f docker-compose.selfhost.yml ps"
  fi

  # Wait for health check
  info "Waiting for backend to be ready..."
  SELFHOST_BACKEND_READY=false
  for i in $(seq 1 45); do
    if curl -sf "http://localhost:${SELFHOST_BACKEND_PORT}/health" >/dev/null 2>&1; then
      SELFHOST_BACKEND_READY=true
      break
    fi
    sleep 2
  done

  if [ "$SELFHOST_BACKEND_READY" = true ]; then
    ok "Multica server is running"
  else
    warn "Backend readiness was not confirmed. Check logs with:"
    echo "  cd $INSTALL_DIR && docker compose -f docker-compose.selfhost.yml logs"
    echo ""
  fi
}


# ---------------------------------------------------------------------------
# Main: Default mode (install / upgrade CLI only)
# ---------------------------------------------------------------------------
run_default() (
  if [ "${1:-}" = "--print-bin-dir" ]; then
    # Keep the installer messages visible and put only the path on stdout.
    exec 3>&1 1>&2
  fi

  printf "\n"
  printf "${BOLD}  Multica — Installer${RESET}\n"
  printf "\n"

  detect_os
  install_cli "$@"
  offer_agent_cli "${1:-}"

  printf "\n"
  printf "${BOLD}${GREEN}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${RESET}\n"
  printf "${BOLD}${GREEN}  ✓ Multica CLI is ready!${RESET}\n"
  printf "${BOLD}${GREEN}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${RESET}\n"
  printf "\n"
  printf "  ${BOLD}Next: configure your environment${RESET}\n"
  printf "\n"
  printf "     ${CYAN}multica setup${RESET}                # Connect to Multica Cloud (multica.ai)\n"
  printf "     ${CYAN}multica setup self-host${RESET}       # Connect to a self-hosted server\n"
  printf "\n"
  print_remote_server_token_hint
  printf "  ${BOLD}Self-hosting?${RESET} Install the server first:\n"
  printf "     curl -fsSL https://raw.githubusercontent.com/cheese-work/re-multica/main/scripts/install.sh | bash -s -- --with-server\n"
  printf "\n"
)

# ---------------------------------------------------------------------------
# Main: With-server mode (provision self-host infrastructure + install CLI)
# ---------------------------------------------------------------------------
run_with_server() {
  printf "\n"
  printf "${BOLD}  Multica — Self-Host Installer${RESET}\n"
  printf "  Provisioning server infrastructure + installing CLI\n"
  printf "\n"

  detect_os
  check_docker
  setup_server
  install_cli
  offer_agent_cli

  printf "\n"
  if [ "$SELFHOST_BACKEND_READY" = true ]; then
    printf "${BOLD}${GREEN}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${RESET}\n"
    printf "${BOLD}${GREEN}  ✓ Multica server is running and CLI is ready!${RESET}\n"
    printf "${BOLD}${GREEN}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${RESET}\n"
  else
    printf "${BOLD}${YELLOW}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${RESET}\n"
    printf "${BOLD}${YELLOW}  ⚠ Multica CLI is ready, but the backend did not pass its health check.${RESET}\n"
    printf "${BOLD}${YELLOW}    Check the logs before connecting:${RESET}\n"
    printf "${BOLD}${YELLOW}    cd %s && docker compose -f docker-compose.selfhost.yml logs${RESET}\n" "$INSTALL_DIR"
    printf "${BOLD}${YELLOW}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${RESET}\n"
  fi
  printf "\n"
  printf "  ${BOLD}Frontend:${RESET}  http://localhost:%s\n" "$SELFHOST_FRONTEND_PORT"
  printf "  ${BOLD}Backend:${RESET}   http://localhost:%s\n" "$SELFHOST_BACKEND_PORT"
  printf "  ${BOLD}Server at:${RESET} %s\n" "$INSTALL_DIR"
  printf "\n"
  printf "  ${BOLD}Next: configure your CLI to connect${RESET}\n"
  printf "\n"
  printf "     ${CYAN}multica setup self-host${RESET}   # Configure + authenticate + start daemon\n"
  printf "\n"
  printf "  ${BOLD}Login:${RESET} configure ${CYAN}RESEND_API_KEY${RESET} in .env for email codes,\n"
  printf "  or read the generated code from backend logs when Resend is unset.\n"
  printf "\n"
  printf "  ${BOLD}To stop all services:${RESET}\n"
  printf "     curl -fsSL https://raw.githubusercontent.com/cheese-work/re-multica/main/scripts/install.sh | bash -s -- --stop\n"
  printf "\n"
}

# ---------------------------------------------------------------------------
# Stop: shut down a self-hosted installation
# ---------------------------------------------------------------------------
run_stop() {
  printf "\n"
  info "Stopping Multica services..."

  if [ -d "$INSTALL_DIR" ]; then
    cd "$INSTALL_DIR"
    if [ -f docker-compose.selfhost.yml ]; then
      docker compose -f docker-compose.selfhost.yml down
      ok "Docker services stopped"
    else
      warn "No docker-compose.selfhost.yml found at $INSTALL_DIR"
    fi
  else
    warn "No Multica installation found at $INSTALL_DIR"
  fi

  if command_exists multica; then
    multica daemon stop 2>/dev/null && ok "Daemon stopped" || true
  fi

  printf "\n"
}

# ---------------------------------------------------------------------------
# Entry point
# ---------------------------------------------------------------------------
main() {
  local mode="default"

  while [ $# -gt 0 ]; do
    case "$1" in
      --with-server) mode="with-server" ;;
      --print-bin-dir) mode="print-bin-dir" ;;
      --local)       mode="with-server" ;;  # backwards compat alias
      --stop)        mode="stop" ;;
      --help|-h)
        echo "Usage: install.sh [--with-server | --stop | --print-bin-dir]"
        echo ""
        echo "  (default)       Install / upgrade the Multica CLI"
        echo "  --with-server   Install CLI + provision a self-host server (Docker)"
        echo "  --stop          Stop a self-hosted installation"
        echo "  --print-bin-dir Install CLI and print its bin directory to stdout"
        echo ""
        echo "Environment variables:"
        echo "  MULTICA_INSTALL_DIR   Self-host server install directory"
        echo "                        (default: \$HOME/.multica/server)"
        echo "  MULTICA_BIN_DIR       Target directory for the CLI binary when"
        echo "                        installing from GitHub Releases"
        echo "                        (uses an existing /usr/local/bin/multica;"
        echo "                        new macOS installs use \$HOME/.local/bin)"
        echo "  MULTICA_SELFHOST_REF  Git ref to check out for self-host assets"
        echo "                        (default: latest release tag, falling back to main)"
        echo ""
        echo "After installation, run 'multica setup' to configure your environment."
        exit 0
        ;;
      *) warn "Unknown option: $1" ;;
    esac
    shift
  done

  case "$mode" in
    default)     run_default ;;
    print-bin-dir) run_default --print-bin-dir ;;
    with-server) run_with_server ;;
    stop)        run_stop ;;
  esac
}

main "$@"
