# SPDX-License-Identifier: GPL-3.0-or-later
# M11 Tier 1 sender: mIRC (evaluation version) under Wine, driven by mIRC script.
#
# The mIRC installer is downloaded from the vendor's site during the build and
# checked against the pinned SHA-256. It is never part of the repository. mIRC
# is shareware: this image runs it as the 30-day evaluation allows (owner
# decision D6). Results from this image are "mIRC under Wine", not Windows.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

ARG WINE_VERSION=10.0~repack-6
ARG MIRC_VERSION=7.86
ARG MIRC_URL=https://www.mirc.com/downloads/mirc/52/mirc786.exe
ARG MIRC_SHA256=66f5ea8f6fb5612967a488675db58eaf8e5b8be8102b880df48e02b1da929537
# First day of this project's mIRC evaluation. entry.py refuses to run more
# than 30 days after it. Do not move it forward to extend the evaluation.
ARG MIRC_EVAL_START=2026-12-16

# mIRC 7.86 ships only a 32-bit mirc.exe, so a pure win32 prefix is enough.
RUN dpkg --add-architecture i386 \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        wine=${WINE_VERSION} wine32:i386=${WINE_VERSION} libwine:i386=${WINE_VERSION} \
        xvfb xauth xdotool x11-utils x11-apps python3 ca-certificates curl procps iproute2 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 10003 mirc

USER mirc
WORKDIR /home/mirc
ENV WINEARCH=win32 WINEPREFIX=/home/mirc/.wine WINEDEBUG=-all \
    MIRC_EVAL_START=${MIRC_EVAL_START}

# Download, verify, install silently (NSIS /S), then delete the installer.
RUN set -eu; \
    curl -fsSL -o /home/mirc/mirc-setup.exe "${MIRC_URL}"; \
    echo "${MIRC_SHA256}  /home/mirc/mirc-setup.exe" | sha256sum -c -; \
    xvfb-run -a sh -c 'wineboot -i && wine /home/mirc/mirc-setup.exe /S "/D=C:\\mIRC" && wineserver -w'; \
    rm -f /home/mirc/mirc-setup.exe; \
    test -f "$WINEPREFIX/drive_c/mIRC/mirc.exe"; \
    printf '%s\n' "${MIRC_VERSION}" > /home/mirc/mirc-version-pinned.txt

COPY --chown=mirc:mirc entry.py sender.mrc mirc.ini /opt/mirc-sender/
ENTRYPOINT ["python3", "-I", "/opt/mirc-sender/entry.py"]
