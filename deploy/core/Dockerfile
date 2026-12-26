# Core image built from a reproducible, checksum-verified binary in dist/.
# Build with scripts/build-core-image.sh; do not compile source in this stage.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG VERSION=dev
ARG BINARY=dist/inferbraid-dev-linux-amd64

LABEL org.opencontainers.image.title="InferBraid Core" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.source="https://github.com/inferbraid/inferbraid"

# Refresh inherited packages as well as the probe dependencies.
RUN apk upgrade --no-cache \
    && apk add --no-cache ca-certificates curl \
    && addgroup -S -g 10001 inferbraid \
    && adduser -S -u 10001 -G inferbraid -h /home/inferbraid inferbraid

COPY ${BINARY} /usr/local/bin/inferbraid
COPY scripts/kube-probe.sh /usr/local/bin/inferbraid-kube-probe

RUN chmod 0755 /usr/local/bin/inferbraid /usr/local/bin/inferbraid-kube-probe \
    && test "$(/usr/local/bin/inferbraid version)" = "${VERSION}"

USER 10001:10001
WORKDIR /home/inferbraid

ENTRYPOINT ["/usr/local/bin/inferbraid"]
CMD ["version"]
