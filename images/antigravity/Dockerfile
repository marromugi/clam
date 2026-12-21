# clam-antigravity:latest, for `clam antigravity`: the Antigravity CLI (agy)
# and git, for arm64. PACKAGES names other Alpine packages to have too.
# Made from the repository's root: `-f images/antigravity/Dockerfile .`
FROM alpine:3.22
ARG PACKAGES=""
# The manifest's on 2026-12-15
ARG VERSION=1.5.31-6688508300099584
ARG SHA512=7be88be634e9bfa30189c5660c71ef2f0e5b24392c4468ae96b83dbb331880b79b68c7afee190c74f891a7486d52b22da5cea8d9dd71246f30f6ec0269cdb00e
RUN apk add --no-cache curl git $PACKAGES
RUN curl -fsSL -o /tmp/agy.tar.gz \
		"https://storage.googleapis.com/antigravity-public/antigravity-cli/$VERSION/linux-arm-musl/cli_linux_arm64_musl.tar.gz" \
	&& echo "$SHA512  /tmp/agy.tar.gz" | sha512sum -c - \
	&& tar -xzf /tmp/agy.tar.gz -C /tmp antigravity \
	&& install -m 755 /tmp/antigravity /usr/local/bin/agy \
	&& rm /tmp/agy.tar.gz /tmp/antigravity \
	&& agy --version
# TOOLS names folders of host/tool, whose install.sh each runs.
ARG TOOLS=""
RUN --mount=type=bind,source=host/tool,target=/clam-tools \
	for t in $TOOLS; do sh "/clam-tools/$t/install.sh" || exit 1; done
LABEL clam.tools="$TOOLS"
