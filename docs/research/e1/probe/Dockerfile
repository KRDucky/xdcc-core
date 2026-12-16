# SPDX-License-Identifier: GPL-3.0-or-later
# E1 probe image: Python 3 (standard library only) and tcpdump.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update && apt-get install -y --no-install-recommends python3 tcpdump \
    && rm -rf /var/lib/apt/lists/*
COPY probe.py /opt/e1/
WORKDIR /opt/e1
ENTRYPOINT ["python3", "-I", "/opt/e1/probe.py"]
