#!/bin/bash
set -euo pipefail

OS="$(uname -s)"

# viam-server holds back every module until this script exits, and it runs again for each new
# module version, so it must not touch the network when nlopt is already installed.
if [[ "$OS" == "Linux" ]]; then
    if ! dpkg -s libnlopt-dev >/dev/null 2>&1; then
        sudo apt-get update
        sudo apt-get install -y --no-install-recommends libnlopt-dev
    fi
elif [[ "$OS" == "Darwin" ]]; then
    if ! brew list nlopt-static >/dev/null 2>&1; then
        brew tap viamrobotics/brews
        brew install nlopt-static
    fi
fi
