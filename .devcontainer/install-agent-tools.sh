#!/usr/bin/env bash
# Install or check the tools in agent-tools.txt. Both container images run this.
#
#   install-agent-tools.sh install   install the tools (run as root)
#   install-agent-tools.sh check     fail if a listed command is missing
# The checksum variables are read indirectly, through ${!sha}.
# shellcheck disable=SC2034
set -euo pipefail

LIST="${AGENT_TOOLS_LIST:-$(dirname "$0")/agent-tools.txt}"

# actionlint and yq have no suitable Debian package. To bump one, change the
# version and copy both checksums from its release page.
ACTIONLINT_VERSION=1.7.12
ACTIONLINT_SHA256_amd64=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
ACTIONLINT_SHA256_arm64=325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6
YQ_VERSION=4.55.1
YQ_SHA256_amd64=6e92be74575f4a03255b0aff9f7fcba37071a26c955387d4f62ca21ed4e190e9
YQ_SHA256_arm64=69d0349df0e6b6bcedc7261d4672c09169505fbbbce277e4a20dcec8ee7580e9

# Prints the list without comments and blank lines.
entries() {
    sed -e 's/#.*//' -e '/^[[:space:]]*$/d' "$LIST"
}

# entries runs in a process substitution, where `set -e` does not see a failure. So check the list first:
# a list that cannot be read, or that names no tool, must fail both modes.
if [ ! -r "$LIST" ] || [ -z "$(entries)" ]; then
    echo "cannot read a tool list from $LIST" >&2
    exit 1
fi

download() { # url sha256 destination
    curl -fsSL --retry 5 --retry-delay 2 --retry-connrefused -o "$3" "$1"
    echo "$2  $3" | sha256sum -c -
}

install_tools() {
    local arch tmp sha packages
    mapfile -t packages < <(entries | awk '$1 != "-" { print $1 }')
    apt-get update
    apt-get install -y --no-install-recommends "${packages[@]}"
    rm -rf /var/lib/apt/lists/*

    # Debian names the fd binary fdfind.
    ln -sf "$(command -v fdfind)" /usr/local/bin/fd

    arch="$(dpkg --print-architecture)"
    tmp="$(mktemp -d)"

    sha="ACTIONLINT_SHA256_${arch}"
    download "https://github.com/rhysd/actionlint/releases/download/v${ACTIONLINT_VERSION}/actionlint_${ACTIONLINT_VERSION}_linux_${arch}.tar.gz" \
        "${!sha}" "${tmp}/actionlint.tar.gz"
    tar -xzf "${tmp}/actionlint.tar.gz" -C "$tmp" actionlint
    install -m 0755 "${tmp}/actionlint" /usr/local/bin/actionlint

    sha="YQ_SHA256_${arch}"
    download "https://github.com/mikefarah/yq/releases/download/v${YQ_VERSION}/yq_linux_${arch}" \
        "${!sha}" "${tmp}/yq"
    install -m 0755 "${tmp}/yq" /usr/local/bin/yq

    rm -rf "$tmp"
}

check_tools() {
    local package commands name missing=0
    while read -r package commands; do
        for name in $commands; do
            case "$name" in
                python:*) python3 -c "import ${name#python:}" >/dev/null 2>&1 && continue ;;
                *) command -v "$name" >/dev/null && continue ;;
            esac
            echo "missing: $name (package: $package)" >&2
            missing=1
        done
    done < <(entries)
    [ "$missing" -eq 0 ] || return 1
    echo "All tools in $(basename "$LIST") are present."
}

case "${1:-}" in
    install) install_tools ;;
    check) check_tools ;;
    *) echo "usage: $0 install|check" >&2; exit 2 ;;
esac
