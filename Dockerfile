FROM alpine:3 AS build
RUN set -eu; \
  version=0.17.1; \
  arch=$(uname -m); \
  case "$arch" in \
    x86_64) sum=3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a ;; \
    aarch64) sum=a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795 ;; \
    *) echo "no Zig for $arch" >&2; exit 1 ;; \
  esac; \
  wget -q -O /tmp/zig.tar.xz "https://ziglang.org/download/$version/zig-$arch-linux-$version.tar.xz"; \
  echo "$sum  /tmp/zig.tar.xz" | sha256sum -c -; \
  mkdir /zig; \
  tar -xJf /tmp/zig.tar.xz -C /zig --strip-components=1; \
  rm /tmp/zig.tar.xz
WORKDIR /femme
COPY build.zig build.zig.zon ./
RUN /zig/zig build --fetch
COPY openapi openapi
COPY src src
# musl makes a static program, which needs no other files. The baseline CPU lets it run on any server.
RUN /zig/zig build -Doptimize=ReleaseSafe -Dtarget="$(uname -m)-linux-musl" -Dcpu=baseline

FROM alpine:3
COPY --from=build /femme/zig-out/bin/femme /femme
USER 65534:65534
ENV FEMME_LISTEN=0.0.0.0:5882
EXPOSE 5882
# femme has no handler for SIGTERM, and Linux ignores that signal for the first process of a container.
STOPSIGNAL SIGKILL
# FEMME_COMMAND picks the part to run where a host cannot pass arguments. An argument wins over it.
ENTRYPOINT ["/bin/sh", "-c", "exec /femme \"${1:-${FEMME_COMMAND:-serve}}\"", "femme"]
