# syntax=docker/dockerfile:1
# AshikaVM image: BusyBox + proot (built here from the official source) + the AshikaVM scripts.
# Small on purpose: nothing in it runs except the start script and proot.

ARG ALPINE_VERSION=3.23

# ---- proot, from https://github.com/proot-me/proot (verified tag) ----
# proot is built on Alpine 3.21: built on 3.23 (newer compiler and kernel headers), proot v5.5.0 breaks
# the Xfce desktop of Ubuntu 26.04 (its panel keeps restarting; tests/gui.sh, 2026-12-09). Only the
# proot binary leaves this stage; the libraries it runs with come from the runtime stage below.
ARG PROOT_BUILD_ALPINE=3.21
FROM alpine:${PROOT_BUILD_ALPINE} AS proot
ARG PROOT_VERSION=v5.5.0
RUN apk add --no-cache build-base linux-headers bsd-compat-headers talloc-dev pkgconf git
RUN git clone --depth 1 --branch "${PROOT_VERSION}" https://github.com/proot-me/proot.git /src
# RISC-V is not in the official proot yet: apply AshikaVM's port (proot/riscv64.patch) for riscv64 only.
# Every CPU: proot/fake-root.patch (no audit warning from sudo; sudo-rs runs under no-new-privileges).
COPY proot/ /patches/
RUN git -C /src apply /patches/fake-root.patch \
 && if [ "$(uname -m)" = riscv64 ]; then git -C /src apply /patches/riscv64.patch; fi
WORKDIR /src/src
RUN make -j"$(nproc)" WITHOUT_PYTHON=1 proot \
 && strip proot \
 && mkdir -p /out/bin /out/libexec/proot \
 && cp proot /out/bin/proot \
 && if [ -f loader/loader ]; then cp loader/loader /out/libexec/proot/loader; fi \
 && /out/bin/proot --version

# ---- the KVM mode's controller (Go, no outside modules) ----
FROM golang:1.26-alpine AS kvm-build
WORKDIR /src
COPY kvm/ ./
RUN go vet ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ashikavm-kvm . && /out/ashikavm-kvm version

# ---- runtime (tag "latest": proot only, small) ----
FROM alpine:${ALPINE_VERSION} AS runtime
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

# ---- runtime with the KVM mode (tag "kvm") ----
# Real virtual machines when the server can use /dev/kvm, proot otherwise.
# QEMU (with its UEFI firmware), qemu-img, swtpm (TPM for Windows 11), xorriso (the cloud-init disc).
FROM runtime AS kvm
USER root
RUN set -eu; \
    case "$(uname -m)" in \
      x86_64) qemu=qemu-system-x86_64 ;; \
      aarch64) qemu=qemu-system-aarch64 ;; \
      *) echo "no KVM build for $(uname -m)"; exit 1 ;; \
    esac; \
    apk add --no-cache "$qemu" qemu-img swtpm xorriso; \
    ls /usr/share/qemu/ | grep -i edk2 || true
COPY --from=kvm-build /out/ashikavm-kvm /opt/ashikavm/bin/ashikavm-kvm
USER container
