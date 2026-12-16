# clam-claude:latest, for `clam claude`: Claude Code, git and Node.
# PACKAGES names other Alpine packages to have too.
FROM alpine:3.22
ARG PACKAGES=""
# npm's "stable" on 2026-12-15
ARG VERSION=2.1.332
RUN apk add --no-cache bash curl git libgcc libstdc++ nodejs npm ripgrep $PACKAGES
RUN npm install --global --no-fund --no-audit "@anthropic-ai/claude-code@$VERSION" \
	&& npm cache clean --force \
	&& claude --version
