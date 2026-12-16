# SPDX-License-Identifier: GPL-3.0-or-later
# E1 bot image: iroffer-dinoex built from the pinned commit. Nothing from
# upstream is copied into this repository; the source is fetched at build time.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS build
ARG IROFFER_REPO=https://github.com/dinoex/iroffer-dinoex
ARG IROFFER_COMMIT=c4dbbeeeedcd53dadeb058255d0e85accdad7d82
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates git gcc make libc6-dev libssl-dev libcrypt-dev pkg-config gawk \
    && rm -rf /var/lib/apt/lists/*
RUN git clone --quiet "$IROFFER_REPO" /src \
    && git -C /src checkout --quiet "$IROFFER_COMMIT" \
    && test "$(git -C /src rev-parse HEAD)" = "$IROFFER_COMMIT"
WORKDIR /src
RUN ./Configure -no-http -no-telnet > /configure.log 2>&1 || (cat /configure.log; exit 1)
RUN make > /make.log 2>&1 || (cat /make.log; exit 1)

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update && apt-get install -y --no-install-recommends libssl3t64 libcrypt1 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 10001 bot
COPY --from=build /src/iroffer /usr/local/bin/iroffer
COPY entrypoint.sh /entrypoint.sh
ARG IROFFER_COMMIT=c4dbbeeeedcd53dadeb058255d0e85accdad7d82
LABEL org.opencontainers.image.revision=$IROFFER_COMMIT
USER bot
WORKDIR /home/bot
ENTRYPOINT ["/bin/sh", "/entrypoint.sh"]
