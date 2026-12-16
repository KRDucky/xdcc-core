# SPDX-License-Identifier: GPL-3.0-or-later
# M11 sender check receiver: Python 3 (standard library only).
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update && apt-get install -y --no-install-recommends python3 \
    && rm -rf /var/lib/apt/lists/*
COPY recv.py /opt/m11/
ENTRYPOINT ["python3", "-I", "/opt/m11/recv.py"]
