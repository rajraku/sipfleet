# Asterisk 24 built from source with a small, known configuration, for local
# development and integration tests. Not meant for production PBXs.
FROM debian:bookworm-slim AS build

ARG ASTERISK_VERSION=24-current
RUN apt-get update && apt-get install -y --no-install-recommends \
        build-essential ca-certificates curl libedit-dev libjansson-dev \
        libssl-dev libsqlite3-dev libxml2-dev uuid-dev pkg-config \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /usr/src
RUN curl -fsSL "https://downloads.asterisk.org/pub/telephony/asterisk/asterisk-${ASTERISK_VERSION}.tar.gz" \
        | tar xz --strip-components=1 \
    && ./configure --with-pjproject-bundled --without-dahdi >/dev/null \
    && make menuselect.makeopts \
    # BUILD_NATIVE (on by default) compiles for this machine's CPU, so a
    # cached image can crash with "illegal instruction" on another runner.
    && menuselect/menuselect --disable BUILD_NATIVE --enable CORE-SOUNDS-EN-ULAW menuselect.makeopts \
    && make -j"$(nproc)" >/dev/null \
    && make install DESTDIR=/out >/dev/null \
    && make samples DESTDIR=/out >/dev/null \
    # Debian's /var/run is a symlink to /run, so move run files there.
    && mkdir -p /out/run && cp -a /out/var/run/. /out/run/ && rm -rf /out/var/run

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates libedit2 libjansson4 libssl3 libsqlite3-0 libxml2 libuuid1 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /
COPY conf/ /etc/asterisk/
EXPOSE 5060/udp
CMD ["asterisk", "-f", "-vvv"]
