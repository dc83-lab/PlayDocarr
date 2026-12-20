# One static Go binary plus five media tools: ffmpeg and ffprobe (built below from the release tarball),
# dovi_tool and hdr10plus_tool (release checksums) and mkvmerge (MKVToolNix's own Debian package,
# checksum pinned).
# The service reads media with them; mkvmerge writes a converted copy only into a file the
# service claimed, and ffprobe reads it back to verify it. Runtime base: debian:13-slim, because
# mkvmerge is a dynamically linked C++ program with no maintained static build
# (docs/decisions/2026-11-21-conversion-pipeline.md, D1).
# FFmpeg 9.1 built here from its signed release tarball (key FCF986EA15E6E293A5644F10B4322F04D67658D8), LGPL
# configuration (no --enable-gpl), every native component, external libraries only from Debian packages of the
# runtime base: zlib, bzip2, iconv (glibc) and dav1d (FFmpeg's own av1 decoder needs hardware). The complete
# corresponding source is the tarball plus the Debian source packages of the image
# (docs/decisions/2026-12-15-own-ffmpeg-build.md, docs/image-sources.md).
# Built on the build machine's own architecture and cross-compiled for the target's, so this stage needs no
# emulator (the final stage still runs the target's apt-get and mkvmerge); the target's Debian -dev packages come
# from the same pinned base.
FROM --platform=$BUILDPLATFORM debian:trixie-slim@sha256:a99cfc517144bc59b1978475ec53b46ecabec7e43635402ee5b77cc54cd1b20a AS ffmpeg
ARG TARGETARCH BUILDARCH
ARG FFMPEG_VERSION=9.1
ARG FFMPEG_SHA256=1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433
RUN set -eu; case "$TARGETARCH" in \
      amd64) echo x86_64-linux-gnu > /triplet; echo x86_64 > /ffarch ;; \
      arm64) echo aarch64-linux-gnu > /triplet; echo aarch64 > /ffarch ;; \
      *) echo "no ffmpeg build for $TARGETARCH"; exit 1 ;; esac; \
    cc=build-essential; \
    if [ "$TARGETARCH" != "$BUILDARCH" ]; then dpkg --add-architecture "$TARGETARCH"; \
      cc="$cc crossbuild-essential-$TARGETARCH"; fi; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl xz-utils nasm pkgconf $cc \
      zlib1g-dev:$TARGETARCH libbz2-dev:$TARGETARCH libdav1d-dev:$TARGETARCH; \
    rm -rf /var/lib/apt/lists/*
RUN set -eu; t=$(cat /triplet); f=ffmpeg-${FFMPEG_VERSION}.tar.xz; \
    curl -fsSL -o /tmp/$f https://ffmpeg.org/releases/$f; \
    echo "$FFMPEG_SHA256  /tmp/$f" | sha256sum -c -; \
    mkdir /src && tar -xJf /tmp/$f -C /src --strip-components=1; \
    cd /src && PKG_CONFIG_LIBDIR=/usr/lib/$t/pkgconfig:/usr/share/pkgconfig ./configure --prefix=/opt/ffmpeg \
      --enable-cross-compile --arch="$(cat /ffarch)" --target-os=linux --cross-prefix="$t-" --pkg-config=pkgconf \
      --disable-autodetect --disable-doc --disable-ffplay --disable-debug --disable-shared --enable-static \
      --enable-zlib --enable-bzlib --enable-iconv --enable-libdav1d; \
    make -j"$(nproc)"; make install; \
    sed -n 's/^#define FFMPEG_CONFIGURATION "\(.*\)"$/\1/p' config.h > /opt/ffmpeg/buildconf.txt; \
    grep -q -- '--enable-libdav1d' /opt/ffmpeg/buildconf.txt; \
    grep -qx '#define CONFIG_GPL 0' config.h; grep -qx '#define CONFIG_NONFREE 0' config.h

FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
ARG DOVI_TOOL_VERSION=2.3.4
RUN set -eu; case "$TARGETARCH" in \
      amd64) a=x86_64;  sum=1844258e13c26607b32224bf1fa82b595d3b35949f5467405fda560daad32b3f ;; \
      arm64) a=aarch64; sum=b4f22a7db56954efe4ed8d02276d0f991799e84602f3584711be6c9df950cb15 ;; \
      *) echo "no dovi_tool build for $TARGETARCH"; exit 1 ;; esac; \
    f=dovi_tool-${DOVI_TOOL_VERSION}-${a}-unknown-linux-musl.tar.gz; \
    curl -fsSL -o /tmp/$f https://github.com/quietvoid/dovi_tool/releases/download/${DOVI_TOOL_VERSION}/$f; \
    echo "$sum  /tmp/$f" | sha256sum -c -; \
    mkdir /tools && tar -xzf /tmp/$f -C /tools && test -x /tools/dovi_tool
ARG HDR10PLUS_TOOL_VERSION=1.7.2
RUN set -eu; case "$TARGETARCH" in \
      amd64) a=x86_64;  sum=06385f37a639d61ba21d4be3150c863846933bc3b58110e094d8fc8f1c2249f2 ;; \
      arm64) a=aarch64; sum=5fb90607cd94296640f1fc2355207b8107b67baac96d37481423d08a9fce437d ;; \
      *) echo "no hdr10plus_tool build for $TARGETARCH"; exit 1 ;; esac; \
    f=hdr10plus_tool-${HDR10PLUS_TOOL_VERSION}-${a}-unknown-linux-musl.tar.gz; \
    curl -fsSL -o /tmp/$f https://github.com/quietvoid/hdr10plus_tool/releases/download/${HDR10PLUS_TOOL_VERSION}/$f; \
    echo "$sum  /tmp/$f" | sha256sum -c -; \
    tar -xzf /tmp/$f -C /tools && test -x /tools/hdr10plus_tool
# The .deb's SHA-256 is read from the repository's signed index (key fingerprint
# D9199745B0545F2E8197062B0F92290A445B9007); pinning the file itself keeps a rebuild exact.
ARG MKVTOOLNIX_VERSION=103.0-0~debian13bunkus01
RUN set -eu; case "$TARGETARCH" in \
      amd64) sum=ab4399db1b5d0fbbe2fb51ebdb24e0f9ddd21e17a4ba814d33ac83206c0ec00b ;; \
      arm64) sum=d6446ff3b4d072febcf0be8ee341edcadfd3e663cd63a76836d78c8d572a75a6 ;; \
      *) echo "no mkvtoolnix build for $TARGETARCH"; exit 1 ;; esac; \
    f=mkvtoolnix_${MKVTOOLNIX_VERSION}_${TARGETARCH}.deb; \
    mkdir /debs && curl -fsSL -o /debs/mkvtoolnix.deb https://mkvtoolnix.download/debian/pool/trixie/main/m/mkvtoolnix/$f; \
    echo "$sum  /debs/mkvtoolnix.deb" | sha256sum -c -
RUN mkdir /data-empty && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /playdocarr ./cmd/playdocarr

FROM debian:trixie-slim@sha256:a99cfc517144bc59b1978475ec53b46ecabec7e43635402ee5b77cc54cd1b20a
COPY --from=build /debs/mkvtoolnix.deb /tmp/mkvtoolnix.deb
# ca-certificates: the service verifies every https server it calls (Telegram, webhooks, a media server behind
# https). The slim base has no root certificates, and without them each of those calls fails with "tls".
RUN set -eu; apt-get update; \
    apt-get install -y --no-install-recommends /tmp/mkvtoolnix.deb ca-certificates zlib1g libbz2-1.0 libdav1d7; \
    rm -rf /var/lib/apt/lists/* /tmp/mkvtoolnix.deb; \
    test -s /etc/ssl/certs/ca-certificates.crt; \
    mkvmerge --version | grep -q '^mkvmerge v103\.'; \
    mkvpropedit --version | grep -q '^mkvpropedit v103\.'
COPY --from=build /playdocarr /playdocarr
COPY --from=ffmpeg /opt/ffmpeg/bin/ffmpeg /usr/local/bin/ffmpeg
COPY --from=ffmpeg /opt/ffmpeg/bin/ffprobe /usr/local/bin/ffprobe
COPY --from=ffmpeg /opt/ffmpeg/buildconf.txt /usr/share/doc/playdocarr/ffmpeg-buildconf.txt
COPY --from=build /tools/dovi_tool /usr/local/bin/dovi_tool
COPY --from=build /tools/hdr10plus_tool /usr/local/bin/hdr10plus_tool
COPY profiles /profiles
# Licences of everything the image ships (scripts/third-party-notices.py); GPL texts are in /usr/share/common-licenses.
COPY LICENSE THIRD_PARTY_NOTICES.md notices/rust-crates.md /usr/share/doc/playdocarr/
# The database directory must be writable by the unprivileged user the image runs as.
COPY --from=build --chown=65532:65532 /data-empty /data
ENV PLAYDOCARR_PROFILES_DIR=/profiles PLAYDOCARR_DATA_DIR=/data PLAYDOCARR_LISTEN=0.0.0.0:8787 \
    PLAYDOCARR_FFMPEG=/usr/local/bin/ffmpeg PLAYDOCARR_FFPROBE=/usr/local/bin/ffprobe \
    PLAYDOCARR_DOVI_TOOL=/usr/local/bin/dovi_tool PLAYDOCARR_HDR10PLUS_TOOL=/usr/local/bin/hdr10plus_tool \
    PLAYDOCARR_MKVMERGE=/usr/bin/mkvmerge \
    PLAYDOCARR_MKVPROPEDIT=/usr/bin/mkvpropedit
# The same unprivileged uid and gid the distroless image used, so existing volumes keep working.
USER 65532:65532
VOLUME /data
EXPOSE 8787
ENTRYPOINT ["/playdocarr"]
CMD ["serve"]
