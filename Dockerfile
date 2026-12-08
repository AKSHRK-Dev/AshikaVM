# syntax=docker/dockerfile:1
# AshikaVM image: BusyBox + proot (built here from the official source) + the AshikaVM scripts.
# Small on purpose: nothing in it runs except the start script and proot.

ARG ALPINE_VERSION=3.21

# ---- proot, from https://github.com/proot-me/proot (verified tag) ----
FROM alpine:${ALPINE_VERSION} AS proot
ARG PROOT_VERSION=v5.5.0
RUN apk add --no-cache build-base linux-headers bsd-compat-headers talloc-dev pkgconf git
RUN git clone --depth 1 --branch "${PROOT_VERSION}" https://github.com/proot-me/proot.git /src
# RISC-V is not in the official proot yet: apply AshikaVM's port (proot/riscv64.patch) for riscv64 only.
# Every CPU: the audit socket reads as "not supported" (proot/netlink-audit.patch), so sudo does not warn.
COPY proot/ /patches/
RUN git -C /src apply /patches/netlink-audit.patch \
 && if [ "$(uname -m)" = riscv64 ]; then git -C /src apply /patches/riscv64.patch; fi
WORKDIR /src/src
RUN make -j"$(nproc)" WITHOUT_PYTHON=1 proot \
 && strip proot \
 && mkdir -p /out/bin /out/libexec/proot \
 && cp proot /out/bin/proot \
 && if [ -f loader/loader ]; then cp loader/loader /out/libexec/proot/loader; fi \
 && /out/bin/proot --version

# ---- runtime ----
FROM alpine:${ALPINE_VERSION}
LABEL org.opencontainers.image.title="AshikaVM" \
      org.opencontainers.image.description="Run Ubuntu, Debian and many other Linux distributions inside a Pterodactyl / Pelican / ASHIKA server (proot, no privileges)" \
      org.opencontainers.image.source="https://github.com/AKSHRK-Dev/AshikaVM" \
      org.opencontainers.image.licenses="MIT"
# talloc: needed by proot. tar: GNU tar (hard links, long names). xz/zstd: unpack and back up. curl: downloads.
RUN apk add --no-cache talloc tar xz zstd curl ca-certificates \
 && adduser -D -h /home/container -s /bin/sh container
COPY --from=proot /out/ /opt/ashikavm/
COPY image/ /opt/ashikavm/
RUN chmod 755 /opt/ashikavm/bin/* /opt/ashikavm/guest/*
USER container
ENV USER=container HOME=/home/container
WORKDIR /home/container
ENTRYPOINT ["/opt/ashikavm/bin/entrypoint"]
CMD ["/opt/ashikavm/bin/ashikavm-start"]
