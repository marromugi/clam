#!/bin/sh
# glab of Alpine 3.22's community repository.
set -eu
apk add --no-cache glab=1.58.0-r5
GLAB_CHECK_UPDATE=false glab --version
